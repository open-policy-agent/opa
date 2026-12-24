// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/storage"
	inmem "github.com/open-policy-agent/opa/v1/storage/inmem/test"
	"github.com/open-policy-agent/opa/v1/util"
)

type partialEvalTestCase struct {
	note                     string
	unknowns                 []string
	disableInlining          []string
	nondeterministicBuiltins bool
	shallow                  bool
	skipPartialNamespace     bool
	query                    string
	modules                  []string
	moduleASTs               []*ast.Module
	data                     string
	input                    string
	wantQueries              []string
	wantQueryASTs            []ast.Body
	wantSupport              []string
	wantSupportASTs          []*ast.Module
	ignoreOrder              bool
	logicalKeywords          bool // opt in to the and/or keywords
}

func TestTopDownPartialEval(t *testing.T) {
	t.Parallel()
	runPartialEvalTests(t, partialEvalTestCases())
}

func partialEvalTestCases() []partialEvalTestCase {
	var domain, unrolled []string
	for i := 1; i <= everyUnrollLimit+1; i++ {
		domain = append(domain, strconv.Itoa(i))
		if i <= everyUnrollLimit {
			unrolled = append(unrolled, fmt.Sprintf("%d > input", i))
		}
	}
	everyUnrolled := strings.Join(unrolled, "; ")
	nested := "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17]"
	everyKept := "every __local0__1, __local1__1 in [" + strings.Join(domain, ", ") + "] { __local4__1 = input; __local1__1 > __local4__1 }"

	return []partialEvalTestCase{
		{
			note:        "empty",
			query:       "true = true",
			wantQueries: []string{``},
		},
		{
			note:        "query vars",
			query:       "x = 1",
			wantQueries: []string{`x = 1`},
		},
		{
			note:        "trivial",
			query:       "input.x = 1",
			wantQueries: []string{`input.x = 1`},
		},
		{
			note:        "trivial reverse",
			query:       "1 = input.x",
			wantQueries: []string{`1 = input.x`},
		},
		{
			note:  "trivial both",
			query: "input.x = input.y",
			wantQueries: []string{
				`input.x = input.y`,
			},
		},
		{
			note:        "transitive",
			query:       "input.x = y; y[0] = z; z = 1; plus(z, 2, 3)",
			wantQueries: []string{`input.x = y; y[0] = 1; plus(1, 2, 3); z = 1`},
		},
		{
			note:  "vars",
			query: "x = 1; y = 2; input.x = x; y = input.y",
			wantQueries: []string{
				`input.x = 1; 2 = input.y; x = 1; y = 2`,
			},
		},
		{
			note:  "complete: substitute",
			query: "input.x = data.test.p; data.test.q = input.y",
			modules: []string{
				`package test
				p = x if { x = "foo" }
				q = x if { x = "bar" }`,
			},
			wantQueries: []string{
				`"foo" = input.x; "bar" = input.y`,
			},
		},
		{
			note:  "iterate vars",
			query: "a = [1,2]; a[i] = x",
			wantQueries: []string{
				`a = [1, 2]; i = 0; x = 1`,
				`a = [1, 2]; i = 1; x = 2`,
			},
		},
		{
			note:  "iterate data",
			query: "data.x[i] = input.x",
			data:  `{"x": [1,2,3]}`,
			wantQueries: []string{
				`input.x = 1; i = 0`,
				`input.x = 2; i = 1`,
				`input.x = 3; i = 2`,
			},
		},
		{
			note:  "iterate data - unknown key",
			query: `data.test.p = true`,
			data:  `{"x": {"foo": 7, "bar": 7}}`,
			modules: []string{
				`
					package test

					p if {
						input.x = k
						data.x[k] = 7
					}
				`,
			},
			wantQueries: []string{`input.x = "foo"`, `input.x = "bar"`},
		},
		{
			note:  "iterate data - unknown key undefined",
			query: `data.test.p = true`,
			data:  `{"x": {"foo": 8, "bar": 8}}`,
			modules: []string{
				`
					package test

					p if {
						input.x = k
						data.x[k] = 7
					}
				`,
			},
			wantQueries: []string{},
		},
		{ // TODO: duplicate for general refs?
			note:  "iterate rules: partial object",
			query: `data.test.p[x] = input.x`,
			modules: []string{
				`package test
				p["a"] = "b"
				p["b"] = "c"
				p["c"] = "d"`,
			},
			wantQueries: []string{
				`"b" = input.x; x = "a"`,
				`"c" = input.x; x = "b"`,
				`"d" = input.x; x = "c"`,
			},
		},
		{ // TODO: duplicate for general refs?
			note:  "iterate rules: partial set",
			query: `input.x = x; data.test.p[x]`,
			modules: []string{
				`package test
				p contains 1
				p contains 2
				p contains 3`,
			},
			wantQueries: []string{
				`input.x = 1; x = 1`,
				`input.x = 2; x = 2`,
				`input.x = 3; x = 3`,
			},
		},
		{
			note:  "iterate keys: sets",
			query: `input = x; s = {1,2}; s[x] = y`,
			wantQueries: []string{
				`input = 1; s = {1, 2}; x = 1; y = 1`,
				`input = 2; s = {1, 2}; x = 2; y = 2`,
			},
		},
		{
			note:  "iterate keys: objects",
			query: `input = x; o = {"a": 1, "b": 2}; o[x] = y`,
			wantQueries: []string{
				`input = "a"; o = {"a": 1, "b": 2}; x = "a"; y = 1`,
				`input = "b"; o = {"a": 1, "b": 2}; x = "b"; y = 2`,
			},
		},
		{
			note:  "iterate keys: saved",
			query: `x = input; y = [x]; z = y[i][j] `,
			wantQueries: []string{
				`x = input; x[j] = z; y = [x]; i = 0`,
			},
		},
		{ // TODO: duplicate for general refs?
			note:  "single term: save",
			query: `input.x = x; data.test.p[x]`,
			modules: []string{
				`package test
				p contains y if { y = "foo" }
				p contains z if { z = "bar" }`,
			},
			wantQueries: []string{
				`input.x = "foo"; x = "foo"`,
				`input.x = "bar"; x = "bar"`,
			},
		},
		{
			note:  "single term: false save",
			query: `input = x; x = false; x`, // last expression must be preserved
			wantQueries: []string{
				`input = false; false; x = false`,
			},
		},
		{
			note:  "reference: partial object",
			query: "data.test.p[x].foo = 1",
			modules: []string{
				`package test
				p[x] = {y: z} if { x = input.x; y = "foo"; z = 1 }
				p[x] = {y: z} if { x = input.y; y = "bar"; z = 2 }`,
			},
			wantQueries: []string{
				`x = input.x`,
			},
		},
		{
			note:  "reference: partial object, general ref",
			query: "data.test.p[x].q.foo = 1",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a`,
			},
		},
		{
			note:  "reference: partial object, general ref (2)",
			query: "data.test.p[x].q.foo",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a`,
			},
		},
		{
			note:  "reference: partial object, general ref (3)",
			query: "data.test.p[x].q",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a`,
				`x = input.b`,
			},
		},
		{
			note:  "reference: partial object, general ref (4)",
			query: "data.test.p[x].q[y]",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a; y = "foo"`,
				`x = input.b; y = "bar"`,
			},
		},
		{
			note:  "reference: partial object, general ref (5)",
			query: "data.test.p[x].q[y] = z",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a; y = "foo"; z = 1`,
				`x = input.b; y = "bar"; z = 2`,
			},
		},
		{
			note:  "reference: partial object, general ref (6)",
			query: "data.test.p = z",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`data.partial.test.p = z`,
			},
			wantSupport: []string{
				`package partial.test
				p[a1].q = {"foo": 1} if { a1 = input.a }
				p[a2].q = {"bar": 2} if { a2 = input.b }`,
			},
		},
		{
			note:  "reference: partial object, general ref (7)",
			query: "data.test.p[x] = z",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }`,
			},
			wantQueries: []string{
				`x = input.a; z = {"q": {"foo": 1}}`,
				`x = input.b; z = {"q": {"bar": 2}}`,
			},
		},
		{
			note:  "reference: partial object, general ref (8)",
			query: "data.test.p = z",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }
				p.foo.r = a if { a = "baz" }
				p.foo.s = a if { a = input.c }`,
			},
			wantQueries: []string{
				`data.partial.test.p = z`,
			},
			wantSupport: []string{
				`package partial.test
				p[a1].q = {"foo": 1} if { a1 = input.a }
				p[a2].q = {"bar": 2} if { a2 = input.b }`,
				`package partial.test.p.foo
				r = "baz" if { true }
				s = a4 if { a4 = input.c }`,
			},
		},
		{
			note:  "reference: partial object, general ref (9)",
			query: "data.test.p[x] = z",
			modules: []string{
				`package test
				p[a].q = {b: c} if { a = input.a; b = "foo"; c = 1 }
				p[a].q = {b: c} if { a = input.b; b = "bar"; c = 2 }
				p.foo.r = a if { a = "baz" }
				p.foo.s = a if { a = input.c }`,
			},
			wantQueries: []string{
				`x = input.a; z = {"q": {"foo": 1}}`,
				`x = input.b; z = {"q": {"bar": 2}}`,
				`x = "foo"; z = {"r": "baz"}`,
				`z = {"s": input.c}; x = "foo"`,
			},
		},
		{
			note:  "reference: partial object, general ref, multiple vars",
			query: `data.test.p = x`,
			modules: []string{
				`package test
				p[q].r[s] := v if { v := "foo"; q := 42; s := "bar" }
				p[q].r[s].t := v if { v := input.x; q := input.y; s := "baz" }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				p[42].r.bar = "foo" if { true }
				p[__local4__2].r.baz.t = __local3__2 if { __local3__2 = input.x; __local4__2 = input.y }`,
			},
		},
		{
			note:  "reference: partial object, general ref, multiple vars (2)",
			query: `data.test.p[42] = x`,
			modules: []string{
				`package test
				p[q].r[s] := v if { v := "foo"; q := 42; s := "bar" }
				p[q].r[s].t := v if { v := input.x; q := input.y; s := "baz" }`,
			},
			wantQueries: []string{
				`x = {"r": {"bar": "foo"}}`,
				`42 = input.y; x = {"r": {"baz": {"t": input.x}}}`,
			},
		},
		{
			note:    "reference: partial object, general ref, multiple vars (2) (shallow)",
			query:   `data.test.p[42] = x`,
			shallow: true,
			modules: []string{
				`package test
				#p[q].r[s] := v if { v := "foo"; q := 42; s := "bar" }
				#p[q].r[s].t := v if { v := input.x; q := input.y; s := "baz" }
				p[q][r][s].t := v if { v := input.x; q := input.y; s := input.z; r := "known" }`,
			},
			wantQueries: []string{
				`data.partial.test.p[42] = x`,
			},
			wantSupport: []string{
				`package partial.test
				p[__local1__1].known[__local2__1].t = __local0__1 if { __local0__1 = input.x; __local1__1 = input.y; __local2__1 = input.z }`,
			},
		},
		{
			note:  "reference: partial set",
			query: "data.test.p[x].foo = 1",
			modules: []string{
				`package test
				p contains x if { x = {y: z}; y = "foo"; z = input.x }
				p contains x if { x = {y: z}; y = "bar"; z = input.x }`,
			},
			wantQueries: []string{
				`1 = input.x; x = {"foo": 1}`,
			},
		},
		{
			note:  "reference: partial set, general ref",
			query: "data.test.p[x][y].foo = 1",
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`1 = input.x; y = {"foo": 1}; x = 42`,
			},
		},
		{
			note:  "reference: partial set, general ref (2)",
			query: "data.test.p[x][y].bar = 1",
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x = 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x = input.y }`,
			},
			wantQueries: []string{
				`1 = input.x; x = input.y; y = {"bar": 1}`,
			},
		},
		{
			note:  "reference: partial set, general ref (3)",
			query: "data.test.p[42][y].foo = 1",
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`1 = input.x; y = {"foo": 1}`,
			},
		},
		{
			note:  "reference: partial set, general ref (4)",
			query: `data.test.p[x][y] = {"foo": 1}`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`1 = input.x; y = {"foo": 1}; x = 42`,
			},
		},
		{
			note:  "reference: partial set, general ref (5)",
			query: `data.test.p[x] = {{"foo": 1}}`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`{{"foo": input.x}} = {{"foo": 1}}; x = 42`, // `1 = input.x; x = 42` would be a more precise optimization (?)
			},
		},
		{
			note:  "reference: partial set, general ref (6)",
			query: `data.test.p`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`data.partial.test.p`,
			},
			wantSupport: []string{
				`package partial.test
				import future.keywords.contains
				p[42] contains {"foo": b1} if { b1 = input.x }
				p[__local1__2] contains {"bar": b2} if { b2 = input.x; __local1__2 = input.y }`,
			},
		},
		{
			note:  "reference: partial set, general ref (7)",
			query: `data.test.p = x`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[x] contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x] contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				import future.keywords.contains
				p[42] contains {"foo": b1} if { b1 = input.x }
				p[__local1__2] contains {"bar": b2} if { b2 = input.x; __local1__2 = input.y }`,
			},
		},
		{
			note:  "reference: partial set, general ref (8)",
			query: `data.test.p = x`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[x].r contains y if { y = {a: b}; a = "foo"; b = input.x; x := 42 }
				p[x].r contains y if { y = {a: b}; a = "bar"; b = input.x; x := input.y }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				import future.keywords.contains
				p[42].r contains {"foo": b1} if { b1 = input.x }
				p[__local1__2].r contains {"bar": b2} if { b2 = input.x; __local1__2 = input.y }`,
			},
		},
		{
			note:  "reference: partial set, general ref, multiple vars",
			query: `data.test.p = x`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[q].r[s] contains x if { x = "foo"; q := 42; s = "bar" }
				p[q].r[s].t contains x if { x = input.x; q := input.y; s = "baz" }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				import future.keywords.contains
				p[42].r.bar contains "foo" if { true }
				p[__local1__2].r.baz.t contains x2 if { x2 = input.x; __local1__2 = input.y }`,
			},
		},
		{
			note:  "reference: partial set, general ref, multiple vars (2)",
			query: `data.test.p[42] = x`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[q].r[s] contains v if { v := "foo"; q := 42; s := "bar" }
				p[q].r[s].t contains v if { v := input.x; q := input.y; s := "baz" }`,
			},
			wantQueries: []string{
				`x = {"r": {"bar": {"foo"}}}`,
				`42 = input.y; x = {"r": {"baz": {"t": {input.x}}}}`,
			},
		},
		{
			note:  "reference: partial set, general ref, multiple vars (3)",
			query: `data.test.p.foo = x`,
			modules: []string{
				`package test
				import future.keywords.contains
				p[q].r[s] contains x if { x = "foo"; q := 42; s = "bar" }
				p[q].r[s].t contains x if { x = input.x; q := input.y; s = "baz" }`,
			},
			wantQueries: []string{
				`"foo" = input.y; x = {"r": {"baz": {"t": {input.x}}}}`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref",
			query: "data.test.p[input.x]",
			modules: []string{
				`package test
				p[q].r[s] = v if { q = {"foo", "bar"}[s]; v = "baz" }
				p.q.r.s := 1`,
			},
			wantQueries: []string{
				`"foo" = input.x`,
				`"bar" = input.x`,
				`"q" = input.x`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (2)",
			query: "data.test.p.foo.r[input.x]",
			modules: []string{
				`package test
				p[q].r[s] = v if { q = {"foo", "bar"}[s]; v = "baz" }
				p.q.r.s := 1`,
			},
			wantQueries: []string{
				`"foo" = input.x`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (3)",
			query: "data.test.p[input.x].r[input.y]",
			modules: []string{
				`package test
				p[q].r[s] = v if { q = {"foo", "bar"}[s]; v = "baz" }
				p.q.r.s := 1`,
			},
			wantQueries: []string{
				`"foo" = input.x; "foo" = input.y`,
				`"bar" = input.x; "bar" = input.y`,
				`"q" = input.x; "s" = input.y`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (4)",
			query: "data.test.p[x].r[y][input.x]",
			modules: []string{
				`package test
				p[q].r[s] = {v: w} if { q = {"foo", "bar"}[s]; v = "baz"; w = "bax" }
				p.q.r.s := {1: 2}`,
			},
			wantQueries: []string{
				`"baz" = input.x; x = "foo"; y = "foo"`,
				`"baz" = input.x; x = "bar"; y = "bar"`,
				`1 = input.x; x = "q"; y = "s"`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (5)",
			query: "data.test.p[x].r[y][input.x] = input.y",
			modules: []string{
				`package test
				p[q].r[s] = {v: w} if { q = {"foo", "bar"}[s]; v = "baz"; w = "bax" }
				p.q.r.s := {1: 2}`,
			},
			wantQueries: []string{
				`"baz" = input.x; "bax" = input.y; x = "foo"; y = "foo"`,
				`"baz" = input.x; "bax" = input.y; x = "bar"; y = "bar"`,
				`1 = input.x; 2 = input.y; x = "q"; y = "s"`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (6)",
			query: `data.test.p[x].r[y][input.x] = "bax"`,
			modules: []string{
				`package test
				p[q].r[s] = {v: w} if { q = {"foo", "bar"}[s]; v = "baz"; w = "bax" }
				p.q.r.s := {1: 2}`,
			},
			wantQueries: []string{
				`"baz" = input.x; x = "foo"; y = "foo"`,
				`"baz" = input.x; x = "bar"; y = "bar"`,
			},
		},
		{
			note:  "reference: partial object, unknown in query ref (7)",
			query: `data.test.p[x].r[y][input.x] = 2`,
			modules: []string{
				`package test
				p[q].r[s] = {v: w} if { q = {"foo", "bar"}[s]; v = "baz"; w = "bax" }
				p.q.r.s := {1: 2}`,
			},
			wantQueries: []string{
				`1 = input.x; x = "q"; y = "s"`,
			},
		},
		{
			note:  "reference: complete",
			query: "data.test.p = 1",
			modules: []string{
				`package test

				p = x if { input.x = x }`,
			},
			wantQueries: []string{
				`input.x = 1`,
			},
		},
		{
			note:  "reference: complete, ref head",
			query: "data.test.p.q = 1",
			modules: []string{
				`package test

				p.q = x if { input.x = x }`,
			},
			wantQueries: []string{
				`input.x = 1`,
			},
		},
		{
			note:  "reference: complete: suffix",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					a = 1
					q[a]
				}

				q = a if {
					a = input
				}`,
			},
			wantQueries: []string{`input[1]`},
		},
		{
			note:  "reference: complete: suffix: ensure unique var",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					a = 1
					b = 2
					q[a] = r[b]
				}

				q = a if {
					a = input.a
				}

				r = b if {
					b = input.b
				}`,
			},
			wantQueries: []string{`input.b[2] = input.a[1]`},
		},
		{
			note:  "reference: head: from query",
			query: "data.test.p[y] = 1",
			modules: []string{
				`package test

				p[x] = 1 if {
					input.foo[x] = z
					x.bar = 1
				}
				`,
			},
			wantQueries: []string{
				`y.bar = 1; z1 = input.foo[y]`,
			},
		},
		{
			note:  "reference: ref head: from query",
			query: "data.test.p.q[y] = 1",
			modules: []string{
				`package test

				p.q[x] = 1 if {
					input.foo[x] = z
					x.bar = 1
				}
				`,
			},
			wantQueries: []string{
				`y.bar = 1; z1 = input.foo[y]`,
			},
		},
		{
			note:  "reference: general ref head: from query",
			query: "data.test.p.q[y].s = 1",
			modules: []string{
				`package test

				p.q[x].s = 1 if {
					input.foo[x] = z
					x.bar = 1
				}
				`,
			},
			wantQueries: []string{
				`y.bar = 1; z1 = input.foo[y]`,
			},
		},
		{
			note:  "reference: head: applied",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					q[x]
					x.a = 1
				}

				q contains x if {
					input[x]
					x.b = 2
				}`,
			},
			// FIXME: is this a problem?
			wantQueries: []string{`
				input[x_ref_01]
				x_ref_01.b = 2
				x_ref_01
				x_ref_01.a = 1
			`},
		},
		{
			note:  "reference: default not required",
			query: "data.test.p = true",
			modules: []string{
				`package test

				default p = false
				p if {
					input.x = 1
				}`,
			},
			wantQueries: []string{`input.x = 1`},
		},
		{
			note:  "namespace: complete",
			query: "data.test.p = x",
			modules: []string{
				`package test
				 p = 1 if { input.y = x; x = 2 }`,
			},
			wantQueries: []string{
				`input.y = 2; x = 1`,
			},
		},
		{
			note:  "namespace: complete head",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = x if { input.x = x }`,
			},
			wantQueries: []string{
				`input.x = x`,
			},
		},
		{
			note:  "namespace: partial set",
			query: "data.test.p[[x, y]]",
			modules: []string{
				`package test
				p contains [y, x] if { input.z = z; z = y; a = input.a; a = x }`,
			},
			wantQueries: []string{
				`input.z = x; y = input.a; x_term_0_0 = [x, y]`,
			},
		},
		{
			note:  "namespace: partial object",
			query: "input.x = x; data.test.p[x] = y; y = 2",
			modules: []string{
				`package test
				p[y] = x if { y = "foo"; x = 2 }`,
			},
			wantQueries: []string{
				`input.x = "foo"; x = "foo"; y = 2`,
			},
		},
		{
			note:  "namespace: partial object, ref head",
			query: "input.x = x; data.test.p.q[x] = y; y = 2",
			modules: []string{
				`package test
				p.q[y] = x if { y = "foo"; x = 2 }`,
			},
			wantQueries: []string{
				`input.x = "foo"; x = "foo"; y = 2`,
			},
		},
		{
			note:  "namespace: partial object, general ref head",
			query: "input.x = x; input.y = y; data.test.p.q[x][y] = z; z = 2",
			modules: []string{
				`package test
				p.q[x][y] = z if { x = "foo"; y = "bar"; z = 2 }`,
			},
			wantQueries: []string{
				`input.x = "foo"; input.y = "bar"; x = "foo"; y = "bar"; z = 2`,
			},
		},
		{
			note:  "namespace: embedding",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = x if { input.x = [y]; y = x }`,
			},
			wantQueries: []string{
				`input.x = [x]`,
			},
		},
		{
			note:  "namespace: multiple",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = [x, z] if { input.x = y; y = x; q = z }
				q = x if { input.y = y; x =  y }`,
			},
			wantQueries: []string{
				`x = [input.x, input.y]`,
			},
		},
		{
			note:  "namespace: calls",
			query: "data.test.p = x",
			modules: []string{
				`package test

				p if {
					a = "a"
					b = input.b
					a != b
				}
				`,
			},
			wantQueries: []string{
				`"a" != input.b; x = true`,
			},
		},
		{
			note:  "namespace: reference head",
			query: "data.test.p = x",
			modules: []string{
				`package test

				p if {
					input = x
					x.foo = true
				}`,
			},
			wantQueries: []string{
				`input.foo = true; x = true`,
			},
		},
		{
			note:  "namespace: reference head: from caller",
			query: "data.test.p[x] = 1",
			modules: []string{
				`package test

				p[x] = 1 if {
					x = input
					x[0] = 1
				}
				`,
			},
			wantQueries: []string{
				`x = input; x[0] = 1`,
			},
		},
		{
			note:  "namespace: function with call composite result (array, nested)",
			query: `data.test.foo(input, [[x, _]]); startswith(x, "foo")`,
			modules: []string{
				`package test
				foo(x) = o if {
				  o := [[x.x, x.y]]
				}
				`},
			wantQueries: []string{
				`x = input.x; _ = input.y; startswith(x, "foo")`,
			},
		},
		{
			note:  "namespace: function with call composite result (object)",
			query: `data.test.foo(input, {"x": x}); startswith(x, "foo")`,
			modules: []string{
				`package test
				foo(x) = o if {
				  o := { "x": x.y }
				}
				`},
			wantQueries: []string{
				`x = input.y; startswith(x, "foo")`,
			},
		},
		{
			note:  "namespace: function with call composite result (object, nested)",
			query: `data.test.foo(input, {"x": [y, z]}); startswith(y, "foo")`,
			modules: []string{
				`package test
				foo(y) = z if {
				  z := { "x": [y.y, y.z] }
				}
				`},
			wantQueries: []string{
				`y = input.y; z = input.z; startswith(y, "foo")`,
			},
		},
		{
			note:  "namespace: function with call composite result (array/object, mixed)",
			query: `data.test.foo(input, {"x": [ { "a": y }, _]}); startswith(y, "foo")`,
			modules: []string{
				`package test
				foo(y) = o if {
				  o := { "x": [ {"a": y.y }, y.z] }
				}
				`},
			wantQueries: []string{
				`y = input.y; _ = input.z; startswith(y, "foo")`,
			},
		},
		{
			note:  "ignore conflicts: complete",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = true if { input.x = 1 }
				p = false if { input.x = 2 }`,
			},
			wantQueries: []string{
				`input.x = 1; x = true`,
				`input.x = 2; x = false`,
			},
		},
		{
			note:  "ignore conflicts: functions",
			query: "data.test.f(1, x)",
			modules: []string{
				`package test
				f(x) = true if { input.x = x }
				f(x) = false if { input.y = x }`,
			},
			wantQueries: []string{
				`input.x = 1; x = true`,
				`input.y = 1; x = false`,
			},
		},
		{
			note:  "ignore conflicts: functions: unknowns",
			query: "data.test.f(input) = x",
			modules: []string{
				`package test
				f(x) = true if { x = 1 }
				f(x) = false if { x = 2 }
				`,
			},
			wantQueries: []string{
				`1 = input; x = true`,
				`2 = input; x = false`,
			},
		},
		{
			note:        "comprehensions: evaluated",
			query:       `x = [true | true]; y = {true | true}; z = {a: true | a = "foo"}`,
			wantQueries: []string{`x = [true]; y = {true}; z = {"foo": true}`},
		},
		{
			note:        "comprehensions: saved",
			query:       `x = [true | input.x = 1]`,
			wantQueries: []string{`x = [true | input.x = 1]`},
		},
		{
			note:  "comprehensions: saved (with namespacing)",
			query: "data.test.p = x; data.test.p = y",
			modules: []string{
				`package test

				p = c if {
					a = input
					c = [1 | b = a[0]]
				}
			`},
			wantQueries: []string{`x = [1 | b1 = input[0]]; y = [1 | b2 = input[0]]`},
		},
		{
			note:        "comprehensions: closure",
			query:       `i = 1; xs = [x | x = data.foo[i]]`,
			wantQueries: []string{`i = 1; xs = ["b"]`},
			data:        `{"foo": ["a", "b", "c"]}`,
		},
		{
			note:        "comprehensions: closure saved",
			query:       `i = 1; xs = [x | x = input.foo[i]]`,
			wantQueries: []string{`xs = [x | x = input.foo[1]; 1 = 1]; i = 1`},
		},
		{
			note:  "tree: no unknown dependencies",
			query: "data.test = x",
			modules: []string{
				`package test.a
				p = 1`,
				`package test
				q["a"] = 2`,
				`package test.b
				r contains 1`,
			},
			wantQueries: []string{`x = {"a": {"p": 1}, "q": {"a": 2}, "b": {"r": {1,}}}`},
		},
		{
			note:  "with: disabled inlining",
			query: "data.test.p = true",
			modules: []string{
				`package test
				p if { input.x = 1; q with input as {"y": 2} }
				q if { input.y = r }
				r = 2`,
			},
			wantQueries: []string{
				`input.x = 1; data.partial.test.q = x_term_1_11 with input as {"y": 2}; x_term_1_11 with input as {"y": 2}`,
			},
			wantSupport: []string{
				`package partial.test
				q = true if { 2 = input.y }`,
			},
		},
		{
			note:  "with: no unknowns",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { q[x] = y with input as 1 }
				q contains y if { x = 1; y = x }
				q contains 2`,
			},
			wantQueries: []string{
				`data.partial.test.q[x1] = y1 with input as 1`,
			},
			wantSupport: []string{
				`package partial.test

				q contains 1
				q contains 2`,
			},
		},
		{
			note:  "with: iteration",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if { q = true with input as 1 }
				q if { r[x] = input }
				r contains 1
				r contains 2`,
			},
			wantQueries: []string{
				`data.partial.test.q = true with input as 1`,
			},
			wantSupport: []string{
				`package partial.test

				q if { 1 = input }
				q if { 2 = input }`,
			},
		},
		{
			note:  "with: unknown value",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { input.x = z; [z] = x; q with data.foo as x }
				q if { data.foo = [1] }`,
			},
			wantQueries: []string{"data.test.q with data.foo as [input.x]"},
		},
		{
			note:  "with: array index into unknown input",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { x := input with input.a[0] as 9; x.a[0] == 9 }`,
			},
			wantQueries: []string{`__local0__1 = input with input.a[0] as 9; __local0__1.a[0] = 9`},
		},
		{
			note:     "with: array index into partly unknown input",
			query:    "data.test.p = true",
			unknowns: []string{"input.a[1]"},
			modules: []string{
				`package test

				p if { x := input with input.a[0] as 9; x.a[0] == 9 }`,
			},
			wantQueries: []string{`__local0__1 = input with input.a[0] as 9; __local0__1.a[0] = 9`},
		},
		{
			note:     "with: array index into unknown data",
			query:    "data.test.p = x",
			unknowns: []string{"data.store"},
			modules: []string{
				`package test

				p := y if { y := data.store.arr with data.store.arr[0] as 9 }`,
			},
			wantQueries: []string{`x = data.store.arr with data.store.arr[0] as 9`},
		},
		{
			note:  "with: unknown value propagates to outputs (eq)",
			query: "data.test.p = z",
			modules: []string{
				`package test

				q = 1 if { input.foo = 1 }
				p = y if { x = q with data.bar as input.bar; plus(x, 1, y) }`,
			},
			wantQueries: []string{"x1 = data.test.q with data.bar as input.bar; plus(x1, 1, z)"},
		},
		{
			note:  "with: unknown value propagates to outputs (ref)",
			query: "data.test.p = z",
			modules: []string{
				`package test

				q contains 1 if { input.foo = 1 }
				p = y if { q[x] with data.bar as input.bar; plus(x, 1, y) }`,
			},
			wantQueries: []string{"data.test.q[x1] with data.bar as input.bar; plus(x1, 1, z)"},
		},
		{
			note:  "with: unknown value propagates to outputs (call)",
			query: "data.test.p = z",
			modules: []string{
				`package test

				f(t) = 1 if { input.foo = t }
				p = y if { f(1, x) with data.bar as input.bar; plus(x, 1, y) }`,
			},
			wantQueries: []string{"data.test.f(1, x1) with data.bar as input.bar; plus(x1, 1, z)"},
		},
		{
			note:  "with: unknown value propagates to outputs (built-in)",
			query: "data.test.p = z",
			modules: []string{
				`package test

				p = y if { time.now_ns(x) with data.bar as input.bar; plus(x, 1, y) }`,
			},
			wantQueries: []string{"time.now_ns(x1) with data.bar as input.bar; plus(x1, 1, z)"},
		},
		{
			note:  "with: ground prefix disabled",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { q[1] = 1 with input as 1 }
				q contains x if { x = 1 }`,
			},
			wantQueries: []string{`data.partial.test.q[1] = 1 with input as 1`},
			wantSupport: []string{
				`package partial.test

				q contains 1`,
			},
		},
		{
			note:  "with: ground prefix disabled with var",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { q[x] = 1 with input as 1 }
				q contains x if { x = 1 }`,
			},
			wantQueries: []string{`data.partial.test.q[x1] = 1 with input as 1`},
			wantSupport: []string{
				`package partial.test

				q contains 1`,
			},
		},
		{
			note:    "with+shallow: partial set elem",
			shallow: true,
			query:   "data.test.p = a",
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains 7 if { false with input as 1 }`,
			},
			wantQueries: []string{`set() = a`},
		},
		{
			note:    "with+shallow: partial obj key",
			shallow: true,
			query:   "data.test.p = a",
			modules: []string{
				`package test

				p[x] = y if { q[x] = y }
				q[7] = 8 if { false with input as 1 }`,
			},
			wantQueries: []string{`{} = a`},
		},
		{
			note:  "with+builtin: no unknowns",
			query: "data.test.p = a",
			modules: []string{
				`package test

				mock_concat(_, _) = "foo/bar"
				p if { q with concat as mock_concat }
				q if { concat("/", ["a", "b"], "foo/bar") }`,
			},
			wantQueries: []string{`a = true`},
		},
		{
			note:  "with+builtin: value replacement",
			query: "data.test.p = a",
			modules: []string{
				`package test

				p if { q with concat as "foo/bar" }
				q if { concat("/", ["a", "b"], "foo/bar") }`,
			},
			wantQueries: []string{`a = true`},
		},
		{
			note:  "with+function: no unknowns",
			query: "data.test.p = a",
			modules: []string{
				`package test
				f(_, _) = "x"
				mock_f(_, _) = "foo/bar"
				p if { q with f as mock_f }
				q if { f("/", ["a", "b"], "foo/bar") }`,
			},
			wantQueries: []string{`a = true`},
		},
		{
			note:  "with+function: value replacement",
			query: "data.test.p = a",
			modules: []string{
				`package test
				f(_, _) = "x"
				p if { q with f as "foo/bar" }
				q if { f("/", ["a", "b"], "foo/bar") }`,
			},
			wantQueries: []string{`a = true`},
		},
		{
			note:     "with+function: support rule specialized to the mock is namespaced",
			query:    "data.test.p = a",
			unknowns: []string{"input"},
			modules: []string{
				`package test
				f(x) := x * 2
				p if { q with f as 1 }
				q if { input.n > 3; f(input.n) < 20 }`,
			},
			skipPartialNamespace: true,
			wantQueries:          []string{`data.partial.__mocks1__.test.q; a = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { input.n > 3 }`,
			},
		},
		{
			note:            "with+function: unmocked caller does not share the mock's support rule",
			query:           "data.test.p = a; data.test.r = b",
			unknowns:        []string{"input"},
			disableInlining: []string{"data.test.q"},
			modules: []string{
				`package test
				f(x) := x * 2
				p if { q with f as 1 }
				r if { q }
				q if { input.n > 3; f(input.n) < 20 }`,
			},
			wantQueries: []string{`data.partial.__mocks1__.test.q; data.partial.test.q; a = true; b = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { input.n > 3 }`,
				`package partial.test

				q if { input.n > 3; input.n * 2 < 20 }`,
			},
		},
		{
			note:            "with+function: each set of mocks gets its own namespace, equal mocks share one",
			query:           "data.test.p = a; data.test.s = b; data.test.t = c",
			unknowns:        []string{"input"},
			disableInlining: []string{"data.test.q"},
			modules: []string{
				`package test
				f(x) := x * 2
				p if { q with f as 1 }
				s if { q with f as 100 }
				t if { q with f as 1 }
				q if { input.n > 3; f(input.n) < input.m }`,
			},
			wantQueries: []string{`data.partial.__mocks1__.test.q; data.partial.__mocks2__.test.q; data.partial.__mocks1__.test.q; a = true; b = true; c = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { input.n > 3; 1 < input.m }`,
				`package partial.__mocks2__.test

				q if { input.n > 3; 100 < input.m }`,
			},
		},
		{
			note:            "with+data: unmocked caller does not share the mock's support rule",
			query:           "data.test.p = a; data.test.r = b",
			unknowns:        []string{"input"},
			disableInlining: []string{"data.test.q"},
			data:            `{"test": {"x": 10}}`,
			modules: []string{
				`package test
				p if { q with data.test.x as 1 }
				r if { q }
				q if { input.n > data.test.x }`,
			},
			wantQueries: []string{`data.partial.__mocks1__.test.q = x_term_1_01 with data.test.x as 1; x_term_1_01 with data.test.x as 1; data.partial.test.q; a = true; b = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { input.n > 1 }`,
				`package partial.test

				q if { input.n > 10 }`,
			},
		},
		{
			note:            "with+input: unmocked caller does not share the mock's support rule",
			query:           "data.test.p = a; data.test.r = b",
			unknowns:        []string{"input.y"},
			disableInlining: []string{"data.test.q"},
			input:           `{"x": 10}`,
			modules: []string{
				`package test
				p if { q with input.x as 1 }
				r if { q }
				q if { input.x == input.y }`,
			},
			wantQueries: []string{`data.partial.__mocks1__.test.q = x_term_1_01 with input.x as 1; x_term_1_01 with input.x as 1; data.partial.test.q; a = true; b = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { 1 = input.y }`,
				`package partial.test

				q if { 10 = input.y }`,
			},
		},
		{
			note:            "with+input: whole input mock, unmocked caller does not share the mock's support rule",
			query:           "data.test.p = a; data.test.r = b",
			unknowns:        []string{"input.y"},
			disableInlining: []string{"data.test.q"},
			input:           `{"x": 10}`,
			modules: []string{
				`package test
				p if { q with input as {"x": 1} }
				r if { q }
				q if { input.x == input.y }`,
			},
			wantQueries: []string{`data.partial.__mocks1__.test.q = x_term_1_01 with input as {"x": 1}; x_term_1_01 with input as {"x": 1}; data.partial.test.q; a = true; b = true`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { 1 = input.y }`,
				`package partial.test

				q if { 10 = input.y }`,
			},
		},
		{
			note:  "with+builtin: unknowns in replacement function",
			query: "data.test.p = a",
			modules: []string{
				`package test

				mock_concat(x, _) = concat(x, input)
				p if { q with concat as mock_concat}
				q if { concat("/", ["a", "b"], "foo/bar") }`,
			},
			wantQueries: []string{`data.partial.test.mock_concat("/", ["a", "b"], "foo/bar"); a = true`},
			wantSupport: []string{
				`package partial.test

				mock_concat(__local0__3, __local1__3) = __local2__3 if {
					__local3__3 = input
					concat(__local0__3, __local3__3, __local2__3)
				}`,
			},
		},
		{
			note:  "with+function: unknowns in replacement function",
			query: "data.test.p = a",
			modules: []string{
				`package test
				f(_) = "x/y"
				mock_f(_) = "foo/bar" if { input.y }
				p if { q with f as mock_f}
				q if { f("/", "foo/bar") }`,
			},
			wantQueries: []string{`data.partial.test.mock_f("/", "foo/bar"); a = true`},
			wantSupport: []string{
				`package partial.test

				mock_f(__local1__3) = "foo/bar" if {
					input.y = x_term_3_03
					x_term_3_03
				}`,
			},
		},
		{
			note:  "with+builtin: unknowns in replaced function's args",
			query: "data.test.p = a",
			modules: []string{
				`package test

				mock_concat(_, _) = ["foo", "bar"]
				p if {
					q with array.concat as mock_concat
				}
				q if {
					array.concat(["foo"], input, ["foo", "bar"])
				}`,
			},
			wantQueries: []string{`
				data.partial.__mocks1__.test.q
				a = true
			`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if {
					data.partial.test.mock_concat(["foo"], input, ["foo", "bar"])
				}`,
				`package partial.test

				mock_concat(__local0__3, __local1__3) = ["foo", "bar"]`,
			},
		},
		{
			note:  "with+function: unknowns in replaced function's args",
			query: "data.test.p = a",
			modules: []string{
				`package test
				my_concat(x, y) = concat(x, y)
				mock_concat(_, _) = "foo,bar"
				p if {
					q with my_concat as mock_concat
				}
				q if {
					my_concat("/", input, "foo,bar")
				}`,
			},
			wantQueries: []string{`
				data.partial.__mocks1__.test.q
				a = true
			`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if {
					data.partial.test.mock_concat("/", input, "foo,bar")
				}`,
				`package partial.test

				mock_concat(__local2__3, __local3__3) = "foo,bar"`,
			},
		},
		{
			note:  "with+builtin: unknowns in replacement function's bodies",
			query: "data.test.p = a",
			modules: []string{
				`package test

				mock_concat(_, _) = ["foo", "bar"] if { input.foo }
				mock_concat(_, _) = ["bar", "baz"] if { input.bar }

				p if { q with array.concat as mock_concat }
				q if { x := array.concat(["foo"], input) }`,
			},
			wantQueries: []string{`
				data.partial.__mocks1__.test.q
				a = true
			`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { __local6__2 = input; data.partial.test.mock_concat(["foo"], __local6__2, __local5__2); __local4__2 = __local5__2 }`,
				`package partial.test

				mock_concat(__local0__3, __local1__3) = ["foo", "bar"] if { input.foo = x_term_3_03; x_term_3_03 }
				mock_concat(__local2__4, __local3__4) = ["bar", "baz"] if { input.bar = x_term_4_04; x_term_4_04 }`,
			},
		},
		{
			note:  "with+function: unknowns in replacement function's bodies",
			query: "data.test.p = a",
			modules: []string{
				`package test
				my_concat(x, y) = concat(x, y)
				mock_concat(_, _) = "foo,bar" if { input.foo }
				mock_concat(_, _) = "bar,baz" if { input.bar }

				p if { q with my_concat as mock_concat }
				q if { x := my_concat(",", input) }`,
			},
			wantQueries: []string{`
				data.partial.__mocks1__.test.q
				a = true
			`},
			wantSupport: []string{
				`package partial.__mocks1__.test

				q if { __local9__2 = input; data.partial.test.mock_concat(",", __local9__2, __local8__2); __local6__2 = __local8__2 }`,
				`package partial.test

				mock_concat(__local2__3, __local3__3) = "foo,bar" if { input.foo = x_term_3_03; x_term_3_03 }
				mock_concat(__local4__4, __local5__4) = "bar,baz" if { input.bar = x_term_4_04; x_term_4_04 }`,
			},
		},
		{
			note:  "save: sub path",
			query: "input.x = 1; input.y = 2; input.z.a = 3; input.z.b = x",
			input: `{"x": 1, "z": {"b": 4}}`,
			wantQueries: []string{
				`input.y = 2; input.z.a = 3; x = 4`,
			},
			unknowns: []string{
				"input.y",
				"input.z.a",
			},
		},
		{
			note:  "save: virtual doc",
			query: "data.test.p = 1; data.test.q = 2",
			modules: []string{
				`package test
				p = x if { x = 1 }
				q = y if { y = input.y }`,
			},
			wantQueries: []string{
				`data.test.p = 1; 2 = input.y`,
			},
			unknowns: []string{
				"input",
				"data.test.p",
			},
		},
		{
			note: "save: enumerate unknown base doc via dynamic ref operand (#5471)",
			// The ref operand plugs to an unknown base document, so the save set
			// cannot match it as written. Enumeration must still save the ref
			// instead of failing with "unknown value".
			query: "data.test.p",
			input: `{"type": "project", "name": "jared"}`,
			modules: []string{
				`package test
				p if {
					some i
					role := data[input.type].user_roles[i]
					role.user_name == input.name
				}`,
			},
			wantQueries: []string{
				`"jared" = data.project.user_roles[__local0__1].user_name`,
			},
			unknowns: []string{
				"data.project.user_roles",
			},
		},
		{
			note:  "automatic shallow inlining: full extent: partial set",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p contains x if { input.x = x }
				p contains x if { input.y = x }`,
			},
			wantQueries: []string{`data.partial.test.p = x`},
			wantSupport: []string{`
				package partial.test
				p contains x1 if { input.x = x1 }
				p contains x2 if { input.y = x2 }
			`},
		},
		{
			note:  "automatic shallow inlining: full extent: partial set, general ref head",
			query: "data.test.p.q = x",
			modules: []string{
				`package test
				import future.keywords.contains
				p.q[r].s contains t if { input.r = r; input.t = t }`,
			},
			wantQueries: []string{`data.partial.test.p.q = x`},
			wantSupport: []string{`
				package partial.test.p
				import future.keywords.contains
				q[r1].s contains t1 if { input.r = r1; input.t = t1 }
			`},
		},
		{
			note:  "automatic shallow inlining: full extent: partial object",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p[x] = y if { x = input.x; y = input.y }
				p[x] = y if { x = input.z; y = input.a }`,
			},
			wantQueries: []string{`data.partial.test.p = x`},
			wantSupport: []string{`
				package partial.test
				p[x1] = y1 if { x1 = input.x; y1 = input.y }
				p[x2] = y2 if { x2 = input.z; y2 = input.a }
			`},
		},
		{
			note:  "automatic shallow inlining: full extent: partial object, general ref head",
			query: "data.test.p.q = x",
			modules: []string{
				`package test
				p.q[x] = y if { x = input.x; y = input.y }
				p.q[r].s[t] = y if { r = input.r; t = input.t; y = input.y }`,
			},
			wantQueries: []string{`data.partial.test.p.q = x`},
			wantSupport: []string{`
				package partial.test.p
				q[r2].s[t2] = y2 if { r2 = input.r; t2 = input.t; y2 = input.y }
				q[x1] = y1 if { x1 = input.x; y1 = input.y }
			`},
		},
		{
			note:  "automatic shallow inlining: full extent: no solutions",
			query: "data.test.p = x",
			modules: []string{
				`package test

				p contains 1 if { input = 1; false }`,
			},
			wantQueries: []string{`x = set()`},
		},
		{
			note:  "automatic shallow inlining: full extent: iteration",
			query: "data.test[x] = y",
			modules: []string{
				`package test

				s contains x if { x = input.x }
				s2[x].u contains y if { x = input.x; y = input.y }
				p[x] = y if { x = input.x; y = input.y }
				p2[x].r[y] = z if { x = input.x; y = input.y; z = input.z }
				r = x if { x = input.x }`,
			},
			wantQueries: []string{
				`data.partial.test.s = y; x = "s"`,
				`data.partial.test.s2 = y; x = "s2"`,
				`data.partial.test.p = y; x = "p"`,
				`data.partial.test.p2 = y; x = "p2"`,
				`y = input.x; x = "r"`,
			},
			wantSupport: []string{`
				package partial.test
				p[x1] = y1 if { x1 = input.x; y1 = input.y }
				p2[x2].r[y2] = z2 if { x2 = input.x; y2 = input.y; z2 = input.z }
				s contains x4 if { x4 = input.x }
				s2[x5].u contains y5 if { x5 = input.x; y5 = input.y }
			`},
		},
		{
			note:  "save: set embedded",
			query: `data.test.p = true`,
			modules: []string{`
				package test
				p if { x = input; {x} = {1} }`},
			wantQueries: []string{`{input} = {1}`},
		},
		{
			note:  "save: call embedded",
			query: "x = input; a = [x]; count([a], n)",
			wantQueries: []string{
				`x = input; count([[x]], n); a = [x]`,
			},
		},
		{
			note:  "save: function with call composite result (array)",
			query: `split(input, "@", [x]); startswith(x, "foo")`,
			wantQueries: []string{
				`split(input, "@", [x]); startswith(x, "foo")`,
			},
		},
		{
			note:  "save: function: ordered",
			query: `input = x; data.test.f(x)`,
			modules: []string{`
				package test
				f(x) = true if { x = 1 }
				else = false if { x = 2 }`},
			wantQueries: []string{
				`input = x; data.test.f(x)`,
			},
		},
		{
			note:  "save: function: zero args",
			query: "data.test.p = true",
			modules: []string{`
				package test
				f() := input.x
				p if f()`},
			wantQueries: []string{`input.x`},
		},
		{
			note:  "save: function: zero args negated",
			query: "data.test.p = true",
			modules: []string{`
				package test
				f() := input.x
				p if not f()`},
			wantQueries: []string{`not input.x`},
		},
		{
			note:  "save: with but no unknowns",
			query: "data.test.p = {1,2}",
			modules: []string{
				`package test
				p contains 1
				p contains 2 if { 1 with data.foo as 1 }`,
			},
			wantQueries: []string{`data.partial.test.p = {1,2}`}, // can't evaluate full extent of `p` because it depends on with statements that will be saved.
			wantSupport: []string{`
				package partial.test

				p contains 1 if { true }
				p contains 2 if { true }   # note: the expression containing 'with' gets partially evaluated because it does not depend on unknowns
			`},
		},
		{
			note:  "else: no unknown dependencies",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = x if { q = x }
				q = 100 if { false } else = 200 if { true }`,
			},
			wantQueries: []string{
				`x = 200`,
			},
		},
		{
			note:  "else: saved",
			query: "data.test.p = x",
			modules: []string{
				`package test
				p = x if { q = x }
				q = 100 if { input.x = 1 } else = 200 if { true }`,
			},
			wantQueries: []string{
				`data.test.q = x`,
			},
		},
		{
			note:  "else: func args unknown transitive",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { input = z; [z] = x; f(x, true) }
				f(x) if { x > 1 } else = false if { x < 0 }`,
			},
			wantQueries: []string{
				`data.test.f([input], true)`,
			},
		},
		{
			note:  "save: ignore ast",
			query: "time.now_ns(x)",
			wantQueries: []string{
				`time.now_ns(x)`,
			},
		},
		{
			note:  "save: ignore ast transitive",
			query: "data.test.p = true",
			modules: []string{
				`package test
				p if { q = x }
				q contains 1 if { time.now_ns() == 1579276766010057000 }`, // full extent, must save caller because time.now_ns() should not be partially evaluated
			},
			wantQueries: []string{"x1 = data.partial.test.q"},
			wantSupport: []string{`
				package partial.test
				q contains 1 if { time.now_ns(1579276766010057000) }
			`},
		},
		{
			note:  "support: default trivial",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = false
				p if { q }
				q if { input.x = 1 }
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				p = true if { input.x = 1 }
				default p = false`,
			},
		},
		{
			note:  "support: default with iteration (disjunction)",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = false
				p if { q }
				q if { input.x = 1 }
				q if { input.x = 2 }
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				p = true if { input.x = 1 }
				p = true if { input.x = 2 }
				default p = false
				`,
			},
		},
		{
			note:  "support: default with iteration (data)",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = false
				p if { q }
				q if { input.x = a[i] }
				a = [1, 2]
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				p = true if { 1 = input.x }
				p = true if { 2 = input.x }
				default p = false`,
			},
		},
		{
			note:  "support: default with disjunction",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = 0
				p = 1 if { q }
				p = 2 if { r }
				q if { input.x = 1 }
				r if { input.x = 2 }
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				p = 1 if { input.x = 1 }
				p = 2 if { input.x = 2 }
				default p = 0
				`,
			},
		},
		{
			note:  "support: default head vars",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = 0
				p = x if { x = 1; input.x = 1 }
				p = x if { input.x = x }
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				default p = 0
				p = 1 if { input.x = 1 }
				p = x2 if { input.x = x2 }
				`,
			},
		},
		{
			note:  "support: default multiple",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = false
				p if { q = true; s } # using q = true syntax to avoid dealing with implicit != false expr
				default q = true  # same value as expr above so default must be kept
				q if { r }
				r if { input.x = 1 }
				r if { input.y = 2 }
				s if { input.z = 3 }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test
				q = true if { input.x = 1 }
				q = true if { input.y = 2 }
				default q = true
				p = true if { data.partial.test.q = true; input.z = 3 }
				default p = false
				`,
			},
		},
		{
			note:  "support: default bindings",
			query: "data.test.p = x",
			modules: []string{
				`package test
				default p = false
				p if { q[x]; not r[x] }
				q contains 1 if { input.x = 1 }
				q contains 2 if { input.y = 2 }
				r contains 1 if { input.z = 3 }`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test

				p = true if { input.x = 1; not input.z = 3 }
				p = true if { input.y = 2 }
				default p = false
				`,
			},
		},
		{
			note:  "support: iterate default",
			query: "data.test[x] = y",
			modules: []string{
				`package test
				default p = 0
				p = 1 if { q }
				q if { input.x = 1 }
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = y; x = "p"`,
				`input.x = 1; x = "q"; y = true`,
			},
			wantSupport: []string{
				`package partial.test
				p = 1 if { input.x = 1 }
				default p = 0`,
			},
		},
		{
			note:  "support: default memoized",
			query: "data.test.q[x] = y; data.test.p = z",
			modules: []string{
				`package test

				q = [1,2]

				default p = false
				p if { input.x = 1 }`,
			},
			wantQueries: []string{
				`data.partial.test.p = z; x = 0; y = 1`,
				`data.partial.test.p = z; x = 1; y = 2`,
			},
			wantSupport: []string{
				`package partial.test

				p = true if { input.x = 1 }
				default p = false`,
			},
		},
		{
			note:  "copy propagation: basic",
			query: "input.x > 1",
			wantQueries: []string{
				"input.x > 1",
			},
		},
		{
			note:  "copy propagation: call terms",
			query: "input.x+1 > 1",
			wantQueries: []string{
				"input.x+1 > 1",
			},
		},
		{
			note:  "copy propagation: virtual",
			query: "data.test.p > 1",
			modules: []string{
				`package test

				p = x if { input.x = y; y = z; z = x }`,
			},
			wantQueries: []string{
				`input.x > 1`,
			},
		},
		{
			note:  "copy propagation: virtual: call",
			query: "data.test.p > 1",
			modules: []string{
				`package test

				p = y if { input.x = x; plus(x, 1, y) }`,
			},
			wantQueries: []string{
				`input.x+1 > 1`,
			},
		},
		{
			note:  "copy propagation: composite",
			query: "data.test.p[0][0] = 1",
			modules: []string{
				`package test

				p = x if { x = [input.x] }
				`,
			},
			wantQueries: []string{
				`input.x[0] = 1`,
			},
		},
		{
			note:  "copy propagation: reference head",
			query: "data.test.p[0] > 1",
			modules: []string{
				`package test

				p = x if { input.x = x }`,
			},
			wantQueries: []string{
				`input.x[0] > 1`,
			},
		},
		{
			note:  "copy propagation: reference head: call",
			query: "data.test.p[0] > 1",
			modules: []string{
				`package test

				p = x if { sort(input.x, y); y = x }`,
			},
			wantQueries: []string{
				// copy propagation cannot remove the intermediate variable currently because
				// sort(input.x, y) is not killed (since y is ultimately used as a ref head.)
				`sort(input.x, x_ref_0); x_ref_0[0] > 1`,
			},
		},
		{
			note:  "copy propagation: var vs dot vs set",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if {
					input.x[i] = a; a.foo = 1	# same semantics as next line
					input.y[j].bar = 2;
					input.z[k]; k.baz = 3		# different semantics from previous two lines
				}`,
			},
			wantQueries: []string{`
				input.x[i1].foo = 1;
				input.y[j1].bar = 2;
				input.z[k1]; k1.baz = 3`,
			},
		},
		{
			note:  "copy propagation: reference head: call transitive with union-find",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					split(input, ":", x)
					y = x
					y[0] = "a"
				}`,
			},
			wantQueries: []string{
				`split(input, ":", x1); x1[0] = "a"`,
			},
		},
		{
			note:  "copy propagation: live built-in output",
			query: "plus(input, 1, x); x = y",
			wantQueries: []string{
				`plus(input, 1, x); y = x`,
			},
		},
		{
			note:  "copy propagation: declared var built-in output",
			query: "some x; plus(input, 1, x); x = y",
			wantQueries: []string{
				`plus(input, 1, y)`,
			},
		},
		{
			note:  "copy propagation: no dependencies",
			query: "data.test.p",
			modules: []string{
				`package test

				p if {
					input.x = ["foo", a]
					input.y = a
				}`,
			},
			wantQueries: []string{
				`input.x = ["foo", a1]; a1 = input.y`,
			},
		},
		{
			note:  "copy propagation: union-find replace head",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					input = y
					x = y
					x.foo = 1
				}`,
			},
			wantQueries: []string{`input.foo = 1`},
		},
		{
			note:  "copy propagation: union-find skip ref head",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					input = y
					x = y
					x.foo = 1
					x = {"foo": 1}
				}`,
			},
			wantQueries: []string{`input.foo = 1; input = {"foo": 1}`},
		},
		{
			note:  "copy propagation: remove equal(A,A) nop",
			query: "data.test.p == 100",
			modules: []string{
				`package test

				p = x if {
					input = x
					x = 100
				}`,
			},
			wantQueries: []string{
				"input = 100",
			},
		},
		{
			note:  "copy propagation: rewrite object key (bug 1177)",
			query: `data.test.p = true`,
			modules: []string{
				`
					package test

					p if {
						x = input.x
						y = input.y
						x = {y: 1}
					}
				`,
			},
			wantQueries: []string{`input.x = {input.y: 1}`},
		},
		{
			note:  "copy propagation: single term test intact",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					input = x
					y = x == 1
					y
				}

			`},
			wantQueryASTs: []ast.Body{
				ast.NewBody(
					ast.NewExpr(
						ast.Equal.Call(ast.NewTerm(ast.InputRootRef.Copy()), ast.InternedTerm(1)),
					),
				),
			},
		},
		{
			note:  "copy propagation: circular reference (bug 3559)",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					q[_]
				}
				q contains x if {
					x = input[x]
				}`,
			},
			wantQueries: []string{`x_term_1_01; x_term_1_01 = input[x_term_1_01]`},
		},
		{
			note:  "copy propagation: circular reference (bug 3071)",
			query: "data.test.p",
			modules: []string{`package test
				p contains y if {
					s := { i | input[i] }
					s & set() != s
					y := sprintf("%v", [s])
				}`,
			},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains __local1__1 if { __local0__1 = {i1 | input[i1]}; neq(and(__local0__1, set()), __local0__1); sprintf("%v", [__local0__1], __local1__1) }
			`},
		},
		{
			note:  "copy propagation: circular reference, intersection call (bug 6428)",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					bt = {tag | some i; tag = input.book.tags[i]}
					ut = {tag | some j; tag = input.user.tags[j]}
					bt & ut == bt
				}`,
			},
			wantQueries: []string{`bt1 = {tag1 | tag1 = input.book.tags[__local0__1]}; ut1 = {tag1 | tag1 = input.user.tags[__local1__1]}; bt1 = and(bt1, ut1)`},
		},
		{
			note:        "copy propagation: tautology in query, input ref",
			query:       "input.a == input.a",
			wantQueries: []string{`__localq0__ = input.a`},
		},
		{
			note:        "copy propagation: tautology in query, var ref, var is input",
			query:       "x := input; x.a == x.a",
			wantQueries: []string{`__localq2__ = input.a`},
		},
		{
			note:  "copy propagation: tautology, input ref",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					input.a == input.a
				}`,
			},
			wantQueries: []string{`input.a`},
		},
		{
			note:  "copy propagation: tautology, var ref, ref is input",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					x := input
					x.a == x.a
				}`,
			},
			wantQueries: []string{`input.a`},
		},
		{
			note:     "copy propagation: tautology, var ref, ref is unknown data",
			query:    "data.test.p",
			unknowns: []string{"data.bar.foo"},
			modules: []string{`package test
				p if {
					data.bar.foo.a == data.bar.foo.a
				}`,
			},
			wantQueries: []string{`data.bar.foo.a`},
		},
		{
			note: "copy propagation: tautology, var ref, ref is input, via unknown",
			// NOTE(sr): If we were having unkowns: [input.foo] and the rule body was
			// input.a == input.a, we'd never reach copy-propagation -- partial eval would
			// have failed before.
			query:    "data.test.p",
			unknowns: []string{"input"},
			modules: []string{`package test
				p if {
					input.foo.a == input.foo.a
				}`,
			},
			wantQueries: []string{`input.foo.a`},
		},
		{
			note:  "copy propagation: tautology, var ref, ref is head var",
			query: "data.test.p(input)",
			modules: []string{`package test
				p(x) if {
					x.a == x.a
				}`,
			},
			wantQueries: []string{`input.a`},
		},
		{
			note:  "copy propagation: unused function argument, unknown ref (#6378)",
			query: "data.test.allow == true",
			// Calling a function with an unknown arg it ignores must not leak the
			// internal placeholder var; the residual only requires the arg defined.
			unknowns: []string{"input.project"},
			modules: []string{`package test
				allowed(_) if { input.subject.on_duty }
				allow if { allowed(input.project) }`},
			input:       `{"subject": {"on_duty": true}}`,
			wantQueries: []string{`input.project`},
		},
		{
			note:  "save set vars are namespaced",
			query: "input = x; data.test.f(1)",
			modules: []string{
				`package test

				f(x) if { x >= x }`,
			},
			wantQueries: []string{
				`input = x`,
			},
		},
		{
			note:  "function inlining: output checked",
			query: "data.test.p = true",
			modules: []string{`
					package test
					f(x) = y if {
						y = x == 1
					}
					p if {
						f(input)
					}
				`},
			wantQueryASTs: []ast.Body{
				ast.NewBody(
					ast.NewExpr(
						ast.Equal.Call(ast.NewTerm(ast.InputRootRef.Copy()), ast.InternedTerm(1)),
					),
				),
			},
		},
		{
			note:  "disable inlining: complete doc",
			query: "data.test.p = true",
			modules: []string{`
				package test
				p if { q; r }
				q if { s[input] }
				q if { t[input] }
				r if { s[input] }
				s contains 1
				s contains 2
				t contains 3
			`},
			wantQueries: []string{
				"data.partial.test.q; 1 = input",
				"data.partial.test.q; 2 = input",
			},
			wantSupport: []string{
				`package partial.test

				q if { 1 = input }
				q if { 2 = input }
				q if { 3 = input } `,
			},
			disableInlining: []string{`data.test.q`},
		},
		{
			note:  "disable inlining: complete doc with suffix",
			query: "data.test.p = true",
			modules: []string{`
				package test
				p if { s; q[x] }
				q = ["a", "b"] if { r[_] = input }
				r = [1, 2]
				s if { r[_] = input }
			`},
			wantQueries: []string{
				"1 = input; data.partial.test.q[x1]",
				"2 = input; data.partial.test.q[x1]",
			},
			wantSupport: []string{
				`package partial.test

				q = ["a", "b"] if { 1 = input }
				q = ["a", "b"] if { 2 = input }`,
			},
			disableInlining: []string{`data.test.q`},
		},
		{
			note:  "disable inlining: function",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if { q[x]; f(x) }
				q = {"a", "b"}
				f(x) if { input = x }
			`},
			wantQueries: []string{
				`data.partial.test.f("a")`,
				`data.partial.test.f("b")`,
			},
			wantSupport: []string{
				`package partial.test

				f(__local0__3) if { input = __local0__3 }`,
			},
			disableInlining: []string{"data.test.f"},
		},
		{
			note:  "disable inlining: partial doc",
			query: "data.test.p = true",
			modules: []string{`
				package test
				p if { q[x]; r[x] }
				q contains x if { s[x] = input }
				r contains x if { s[x] = input }
				s contains 1
				s contains 2
			`},
			wantQueries: []string{
				"data.partial.test.q[1]; 1 = input",
				"data.partial.test.q[2]; 2 = input",
			},
			wantSupport: []string{
				`package partial.test

				q contains 1 if { 1 = input }
				q contains 2 if { 2 = input }`,
			},
			disableInlining: []string{`data.test.q`},
		},
		{
			note:  "disable inlining: partial doc with suffix",
			query: "data.test.p = true",
			modules: []string{`
				package test
				p if { y = 0; q[x][y]; r }
				q[x] = [1, 2] if { s[x] = input }
				r if { input = 1 }
				r if { input = 2 }
				s["a"] = 3
				s["b"] = 4
			`},
			wantQueries: []string{
				"data.partial.test.q[x1][0]; input = 1",
				"data.partial.test.q[x1][0]; input = 2",
			},
			wantSupport: []string{
				`package partial.test.q

				a = [1, 2] if { 3 = input }
				b = [1, 2] if { 4 = input }`,
			},
			disableInlining: []string{`data.test.q`},
		},
		{
			note:  "disable inlining: disable on prefix",
			query: "data.test.foo.p = true",
			modules: []string{
				`package test.foo

				p if {
					data.test.bar.q[input.x]
				}`,

				`package test.bar

				q contains x if { data.test.baz.r[x] }`,

				`package test.baz

				r contains 1
				r contains 2`,
			},
			disableInlining: []string{"data.test.bar"},
			wantQueries:     []string{`data.partial.test.bar.q[input.x]`},
			wantSupport: []string{
				`package partial.test.bar

				q contains 1
				q contains 2`,
			},
		},
		{
			note:  "disable inlining: base document enumeration",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { k = "foo"; m = "bar"; data.base[k][x][m] = 1 }`,
			},
			disableInlining: []string{"data.base"},
			wantQueries:     []string{"data.base.foo[x1].bar = 1"},
		},
		{
			note:  "disable inlining: base document extent",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { k = "bar"; data.base.foo[k].baz = 1 }`,
			},
			disableInlining: []string{"data.base"},
			wantQueries:     []string{"data.base.foo.bar.baz = 1"},
		},
		{
			note:  "disable inlining: comprehension treats as unknown",
			query: "data.test.p = [1]",
			modules: []string{
				`package test

				p = x if { x = [1 | q] }

				q if { r }

				r = true`,
			},
			disableInlining: []string{"data.test.r"},
			wantQueries:     []string{"[1] = [1 | data.test.q]"},
		},
		{
			note:  "disable inlining: partial rule full extent treats as unknown",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { q = {1,2,3} }

				q contains 1
				q contains 2
				q contains 3 if { r }

				r = true`,
			},
			disableInlining: []string{"data.test.r"},
			wantQueries:     []string{"data.partial.test.q = {1, 2, 3}"},
			wantSupport: []string{`
				package partial.test

				q contains 1
				q contains 2
				q contains 3 if { data.partial.test.r }
				r = true
			`},
		},
		{
			note:  "disable inlining: ref prefix",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					q[input.x]
				}

				q = {a | data.base[a]}`,
			},
			disableInlining: []string{"data.base.foo.bar"},
			wantQueries:     []string{`x_ref_01 = {a2 | data.base[a2]}; x_ref_01[input.x]`},
		},
		{
			note:  "shallow inlining: complete rules",
			query: "data.test.p = true",
			modules: []string{
				`
					package test

					p if {
						q = 1
					}

					q = x if {
						r  # 'r' should be inlined completely
						y = input.x
						x = y
					}

					r if { s }

					s = true
				`,
			},
			shallow:     true,
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{
				`package partial.test

				q = x2 if { y2 = input.x; x2 = y2 }
				p if { data.partial.test.q = 1 }
				`,
			},
		},
		{
			note:  "shallow inlining: function not inlined if no unknowns in rule bodies, but in args",
			query: "data.test.p = true",
			modules: []string{`
					package test

					f(x) = y if {
						y = x == 1
					}
					f(x) = y if {
						y = x == 2
					}
					p if {
						f(input)
					}
				`},
			shallow:     true,
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{
				`package partial.test

				p = true if { __local4__1 = input; data.partial.test.f(__local4__1) }
				f(__local0__2) = y2 if { equal(__local0__2, 1, __local2__2); y2 = __local2__2 }
				f(__local1__3) = y3 if { equal(__local1__3, 2, __local3__3); y3 = __local3__3 }`,
			},
		},
		{
			note:    "shallow inlining: function with unknowns in rule body",
			query:   "data.test.f(1, x)",
			shallow: true,
			modules: []string{
				`package test
				f(x) = true if { input.x = x }
				f(x) = false if { input.y = x }`,
			},
			wantQueries: []string{`data.partial.test.f(1, x)`},
			wantSupport: []string{
				`package partial.test
				f(__local0__1) = true if { input.x = __local0__1 }
				f(__local1__2) = false if { input.y = __local1__2 }`,
			},
		},
		{
			note:    "shallow inlining: functions with no unknowns in rule body or output, always true",
			query:   "data.test.f(1, y)",
			shallow: true,
			modules: []string{
				`package test
				f(x) = true if { x >= 1 }
				f(x) = false if { x < 0 }
				f(x) = "meow" if { false }`,
			},
			wantQueries: []string{`y = true`},
		},
		{
			note:    "shallow inlining: functions with multiple args, no unknowns",
			query:   "data.test.f(1, [1,2,3], y)",
			shallow: true,
			modules: []string{
				`package test
				f(x, y) = true if { x > 1 }
				f(x, y) = false if {
					x <= 0
					count(y) == 3
				}`,
			},
			wantQueries: []string{},
		},
		{
			note:    "shallow inlining: functions that are always undefined",
			query:   "data.test.f(1, y)",
			shallow: true,
			modules: []string{
				`package test
				f(x) = "uhm" if { input.x = "x"; false }
				f(x) = "like" if { input.y = "y"; false }
				f(x) = "whatever" if { false }`,
			},
			wantQueries: []string{},
		},
		{
			note:    "shallow inlining: functions with non-var arguments",
			query:   "data.test.f(1, y)",
			shallow: true,
			modules: []string{
				`package test
				f(true) = true
				f(x) = false if { x != true }`,
			},
			wantQueries: []string{`y = false`},
		},
		{
			note:    "shallow inlining: functions with unknown call-site arguments",
			query:   "input = x; data.test.f([1, x])",
			shallow: true,
			modules: []string{
				`package test
				f([x, y]) if {
				  z = 7
				  x > (y+z)
				}`,
			},
			wantQueries: []string{`input = x; data.partial.test.f([1, x])`},
			wantSupport: []string{
				`package partial.test
				f([__local0__1, __local1__1]) = true if {
					plus(__local1__1, 7, __local2__1)
					gt(__local0__1, __local2__1)
				}`,
			},
		},
		{
			note:    "shallow inlining: function unknowns transitive",
			query:   "data.test.p = true",
			shallow: true,
			modules: []string{
				`
					package test

					p if {
						f(1)
					}

					f(x) if {
						g(x)
					}

					g(x) if {
						x = input
					}
				`,
			},
			wantQueries: []string{`data.partial.test.p = true`},
			wantSupport: []string{
				`
					package partial.test

					p if { data.partial.test.f(1) }
					f(__local0__2) if { data.partial.test.g(__local0__2) }
					g(__local1__3) if { __local1__3 = input }
				`,
			},
		},
		{
			note:    "shallow inlining: function unknowns transitive - mixed",
			query:   "data.test.p = true",
			shallow: true,
			modules: []string{
				`
					package test

					p if {
						f(1) # unknown dependency so must be saved
						h(8) # known so can be evaluated
					}

					f(x) if {
						g(x)
					}

					g(x) if {
						x = input
					}

					h(x) if {
						x > 7
					}
				`,
			},
			wantQueries: []string{`data.partial.test.p = true`},
			wantSupport: []string{
				`
					package partial.test

					p if { data.partial.test.f(1) }
					f(__local0__2) if { data.partial.test.g(__local0__2) }
					g(__local1__3) if { __local1__3 = input }
				`,
			},
		},
		{
			note:    "shallow inlining: functions with unknowns in body, result passed to builtin",
			query:   "data.test.p",
			shallow: true,
			modules: []string{
				`package test
				p if {
				  y = f(1)
				  count(y)
				}

				f(x) = [] if {
					# NOTE(sr): if we use '_' here, we cannot ever have a match
					# when comparing the actual and expected support modules.
					_x = input  # anything dependent on an unknown will do
				}`,
			},
			wantQueries: []string{`data.partial.test.p = x_term_0_0; x_term_0_0`},
			wantSupport: []string{
				`package partial.test
				p if {
					data.partial.test.f(1, __local1__1)
					y1 = __local1__1
					count(y1)
				}
				f(__local0__2) = [] if { _x2 = input }
				`,
			},
		},
		{
			note:  "comprehensions: ref heads (with namespacing)",
			query: "data.test.p = true; input.x = x",
			modules: []string{ // include an unknown in the comprehension to force saving
				`package test

				p if {
					x = [0]; y = {true | x[0]; input.y = 1}
				}
			`},
			wantQueries: []string{`y1 = {true | x1[0]; input.y = 1; x1 = [0]}; input.x = x`},
		},
		{
			note:  "comprehensions: vars in scope, unused in comprehension",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					y = { 1 | input }
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { y2 = {1 | input} }
			`},
		},
		{
			note:  "comprehensions: vars in scope, used in lhs body (set)",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					{ 1 | input; x } = y
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { {1 | input; x2; x2 = true} = y2 }
			`},
		},
		{
			note:  "comprehensions: vars in scope, used in lhs term (set)",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					{ x | input } = y
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { {x2 | input; x2 = true} = y2 }
			`},
		},
		{
			// NOTE(sr): To actually have the vars in the rhs, we'll need to provide two
			// comprehensions -- otherwise, the arguments would be flipped and we'd have
			// the vars in lhs again.
			note:  "comprehensions: vars in scope, used in rhs body (set)",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					{ false | input }  = { true | input; x }
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { {false | input} = {true | input; x2; x2 = true} }
			`},
		},
		{
			note:  "comprehensions: vars in scope, used in rhs term (set)",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					{ false | input } = { x | input }
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { {false | input} = {x2 | input; x2 = true} }
			`},
		},
		{
			note:  "comprehensions: vars in scope, used in rhs value (object)",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains x if { q[x] }
				q contains x if {
					{ "foo": false | input } = { "foo": x | input }
					x = true
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains true if { {"foo": false | input} = {"foo": x2 | input; x2 = true} }
			`},
		},
		{
			// Regression test for https://github.com/open-policy-agent/opa/issues/5226,
			// fixed by https://github.com/open-policy-agent/opa/pull/5913.
			note:  "comprehensions: head var bound to unknown, used in comprehension",
			query: `data.test.p`,
			modules: []string{
				`package test

				p contains a if { q[a] }
				q contains a if {
					a = input
					f = [1 | a]
				}
			`},
			wantQueries: []string{`data.partial.test.p`},
			wantSupport: []string{`package partial.test
				p contains a2 if { a2 = input; f2 = [1 | a2]; a2 }
			`},
		},
		{
			note:        "comprehensions: ref heads (with live vars)",
			query:       "x = [0]; y = {true | x[0]; input.y = 1}", // include an unknown in the comprehension to force saving
			wantQueries: []string{`y = {true | x[0]; input.y = 1; x = [0]}; x = [0]`},
		},
		{
			note:  "multiple removed eqs",
			query: "data.test.p",
			modules: []string{`
				package test

				p = x if {
					a = input.foo1
					b = input.foo2
					c = input.foo3
					d = input.foo4
					e = input.foo5
					x = true
				}`,
			},
			wantQueries: []string{`
				e1 = input.foo5
				d1 = input.foo4
				c1 = input.foo3
				b1 = input.foo2
				a1 = input.foo1`},
		},
		{
			note:  "partial object rules not memoized",
			query: "data.test.p",
			modules: []string{`
				package test

				p if { q.foo }
				p if { q.foo }

				q[x] = 1 if { input[x] }`,
			},
			wantQueries: []string{`input.foo`, `input.foo`},
		},
		{
			note:  "partial set rules not memoized",
			query: "data.test.p",
			modules: []string{`
				package test

				p if { q.foo }
				p if { q.foo }

				q contains x if { input[x] }`,
			},
			wantQueries: []string{`input.foo`, `input.foo`},
		},
		{
			note:  "package path copied when skip partial namespace enabled (bug 3302)",
			query: "data.test.p = x",
			modules: []string{`
				package test
				pkg = "foo" if { input.x = "foo" }
				pkg = "bar" if { input.x = "bar" }
				p = x if { k = pkg; x = data.other[k].p }
			`, `
				package other.foo
				p = 1 if { input = a }
			`, `
				package other.bar
				p = 2 if { input = a }
			`},
			wantQueries: []string{"data.test.p = x"},
			wantSupport: []string{
				`
					package other.foo

					p = 1 if { input = a5 }
				`,
				`
					package other.bar

					p = 2 if { input = a4 }
				`,
				`
					package test

					pkg = "foo" if { input.x = "foo" }

					pkg = "bar" if { input.x = "bar" }

					p = x1 if { data.test.pkg = k1; "bar" = k1; data.other[k1].p = x1 }
					p = x1 if { data.test.pkg = k1; "foo" = k1; data.other[k1].p = x1 }
				`,
			},
			shallow:              true,
			skipPartialNamespace: true,
		},
		{
			note:  "every: empty domain, no unknowns",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [] { x }
				}`},
			wantQueries: []string{``},
		},
		{
			note:  "every: no unknowns",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [1, 2, 3] { x != 4 }
				}`},
			wantQueries: []string{``},
		},
		{
			note:  "every: empty domain, unknowns in body",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [] { x > input }
				}`},
			wantQueries: []string{``},
		},
		{
			note:  "every: known domain, unknowns in body",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [1, 2, 3] { x > input }
				}`},
			wantQueries: []string{`1 > input; 2 > input; 3 > input`},
		},
		{
			note:  "every: known domain, unknowns in body (with call+assignment)",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [1, 2, 3] { y := x+10; y > input }
				}`},
			wantQueries: []string{`11 > input; 12 > input; 13 > input`},
		},
		{
			note:  "every: known domain, unknowns in body, body impossible",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in [1, 2, 3] { false; x > input }
				}`},
			wantQueries: []string{},
		},
		{
			note:  "every: unrolled, known domain, unknowns in body",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2, 3] { x > input } }`},
			wantQueries: []string{`1 > input; 2 > input; 3 > input`},
		},
		{
			note:  "every: known domain, with modifier on the every",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2] { x in input } with input as [1, 2, 1, 0] }`},
			wantQueries: []string{`every __local0__1, __local1__1 in [1, 2] { __local3__1 = input; internal.member_2(__local1__1, __local3__1) } with input as [1, 2, 1, 0]`},
		},
		{
			note:  "every: unrolled, empty domain",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [] { x > input } }`},
			wantQueries: []string{``},
		},
		{
			note:  "every: unrolled, key and value",
			query: "data.test.p",
			modules: []string{`package test
				p if { every i, x in ["a", "b"] { i < input; x != input } }`},
			wantQueries: []string{`0 < input; "a" != input; 1 < input; "b" != input`},
		},
		{
			note:  "every: unrolled, object domain",
			query: "data.test.p",
			modules: []string{`package test
				p if { every k, v in {"a": 1, "b": 2} { v > input[k] } }`},
			wantQueries: []string{`1 > input.a; 2 > input.b`},
		},
		{
			note:  "every: unrolled, object domain, value only",
			query: "data.test.p",
			modules: []string{`package test
				p if { every v in {"a": 1, "b": 2} { v > input } }`},
			wantQueries: []string{`1 > input; 2 > input`},
		},
		{
			note:  "every: unrolled, object domain, key only",
			query: "data.test.p",
			modules: []string{`package test
				p if { every k, _ in {"a": 1, "b": 2} { input[k] > 0 } }`},
			wantQueries: []string{`input.a > 0; input.b > 0`},
		},
		{
			note:  "every: unrolled, array domain, key only",
			query: "data.test.p",
			modules: []string{`package test
				p if { every i, _ in [10, 20] { i < input } }`},
			wantQueries: []string{`0 < input; 1 < input`},
		},
		{
			note:  "every: unrolled, set domain, key and value",
			query: "data.test.p",
			modules: []string{`package test
				p if { every k, v in {1, 2} { k < input; v > input } }`},
			wantQueries: []string{`1 < input; 1 > input; 2 < input; 2 > input`},
		},
		{
			note:  "every: unrolled, set domain",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in {1, 2} { x > input } }`},
			wantQueries: []string{`1 > input; 2 > input`},
		},
		{
			note:  "every: unrolled, body with a local",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2] { y := x + 10; y > input } }`},
			wantQueries: []string{`11 > input; 12 > input`},
		},
		{
			note:  "every: unrolled, body false for one element",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2] { x != 1; x > input } }`},
			wantQueries: []string{},
		},
		{
			note:  "every: unrolled, outer variable",
			query: "data.test.p",
			modules: []string{`package test
				import future.keywords.not
				p if {
					y := 3
					every x in [1, 2] { x != 0; input > y }
				}`},
			wantQueries: []string{`input > 3; input > 3`},
		},
		{
			note:  "every: unrolled, body with alternatives",
			query: "data.test.p",
			modules: []string{`package test
				import future.keywords.not
				ok(x) if x > input
				ok(x) if x < input
				p if { every x in [1, 2] { ok(x) } }`},
			wantQueries: []string{`1 > input; 2 > input`, `1 > input; 2 < input`, `1 < input; 2 > input`, `1 < input; 2 < input`},
			ignoreOrder: true,
		},
		{
			note:  "every: unrolled, domain at the limit",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in numbers.range(1, 32) { x > input } }`},
			wantQueries: []string{everyUnrolled},
		},
		{
			note:  "every: unrolled, object element used as ref head",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [{"a": 1}] { x.a == input.y } }`},
			wantQueries: []string{`1 = input.y`},
		},
		{
			note:  "every: unrolled, array element used as ref head",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [[1, 2], [3, 4]] { x[1] > input } }`},
			wantQueries: []string{`2 > input; 4 > input`},
		},
		{
			note:  "every: unrolled, nested within the limit",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2] { every y in [3, 4] { x < input; y < input } } }`},
			wantQueries: []string{`1 < input; 3 < input; 1 < input; 4 < input; 2 < input; 3 < input; 2 < input; 4 < input`},
		},
		{
			note:  "every: unrolled, nested over the limit",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in [1, 2] { every y in numbers.range(1, 17) { y > input; x > 0 } } }`},
			wantQueries: []string{
				"every __local2____e11, __local3____e11 in " + nested + " { __local7____e11 = input; __local3____e11 > __local7____e11; 1 > 0}; " +
					"every __local2____e21, __local3____e21 in " + nested + " { __local7____e21 = input; __local3____e21 > __local7____e21; 2 > 0}",
			},
		},
		{
			note:  "every: unrolled, domain over the limit",
			query: "data.test.p",
			modules: []string{`package test
				p if { every x in numbers.range(1, 33) { x > input } }`},
			wantQueries: []string{everyKept},
		},
		{
			note:  "every: unknown domain",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in input { x > 1 }
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input { __local1__1 > 1 }`},
		},
		{
			note:  "every: in-scope var in body",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					y := 3
					every x in [1, 2] { x != 0; input > y }
				}`},
			wantQueries: []string{`input > 3; input > 3`},
		},
		{
			note:  "every: unknown domain, call in body",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					every x in input {
						y = concat(",", [x])
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input { concat(",", [__local1__1], __local3__1); y1 = __local3__1 }`},
		},
		{
			note:  "every: closing over function args",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					f(input)
				}
				f(x) if {
					every y in [1] {
						a = x
						1 == y
					}
				}`},
			wantQueries: []string{``},
		},
		{
			note:  "every: nested and closing over function args",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					f(input)
				}
				f(x) if {
					every y in [1] {
						every z in [2] {
							a = x
							z > y
						}
					}
				}`},
			wantQueries: []string{``},
		},
		{
			note:  "every: in-scope var in set comprehension",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						{y | y := input.y; y < x}
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					{__local3__1 | __local3__1 = input.y; lt(__local3__1, __local2__1)}
				}`},
		},
		{
			note:  "every: in-scope var in nested set comprehensions",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every x in input.x {
						{y | 
							y := input.y
							y < x
							{z | 
								z := input.z
								z < x
								z > y
							}
						}
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.x { 
				{__local2__1 |
					__local2__1 = input.y
					lt(__local2__1, __local1__1)
					{__local3__1 |
						__local3__1 = input.z
						lt(__local3__1, __local1__1)
						gt(__local3__1, __local2__1)}
					}
				}`},
		},
		{
			note:  "every: in-scope var in set comprehension, assigned",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						z := {y | y := input.y; y < x}
						z != {x}
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					__local4__1 = {__local3__1 | __local3__1 = input.y; lt(__local3__1, __local2__1)}
					neq(__local4__1, {__local2__1})
				}`},
		},
		{
			note:  "every: in-scope var in array comprehension",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						[y | y := input.y; y < x]
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					[__local3__1 | __local3__1 = input.y; lt(__local3__1, __local2__1)]
				}`},
		},
		{
			note:  "every: in-scope var in array comprehension, assigned",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						z := [y | y := input.y; y < x]
						z != [x]
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					__local4__1 = [__local3__1 | __local3__1 = input.y; lt(__local3__1, __local2__1)]
					neq(__local4__1, [__local2__1])
				}`},
		},
		{
			note:  "every: in-scope var in object comprehension",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						{k: v | k := input.k; v := x}
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					{__local3__1: __local4__1 | __local3__1 = input.k; __local4__1 = __local2__1}
				}`},
		},
		{
			note:  "every: in-scope var in object comprehension, assigned",
			query: "data.test.p = true",
			modules: []string{`package test
				p if {
					every a in input.z {
						a == 1
						x := input.x
						z := {k: v | k := input.k; v := x}
						z != {"_": x}
					}
				}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.z {
					__local1__1 = 1
					__local2__1 = input.x
					__local5__1 = {__local3__1: __local4__1 | __local3__1 = input.k; __local4__1 = __local2__1}
					neq(__local5__1, {"_": __local2__1})
				}`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/5367
			note:  "copypropagation: keep equations that are only found in comprehensions, inlined function call",
			query: "data.test.p",
			modules: []string{`package test
			key_exists(obj, k) if { x = obj[k] }

			p if {
				key_exists(input, "foo")
				{ true | input.foo }
			}`},
			wantQueries: []string{`{true | input.foo} = x_term_1_21; x_term_1_21; x2 = input.foo`},
		},
		{ // condensed form of the test above
			note:  "copypropagation: keep equations that are only found in comprehensions",
			query: "data.test.p",
			modules: []string{`package test
			p if {
				x = input.foo
				{ true | input.foo }
			}`},
			wantQueries: []string{`{true | input.foo} = x_term_1_11; x_term_1_11; x1 = input.foo`},
		},
		{
			note:  "copypropagation: keep equations that are only found in 'every' body",
			query: "data.test.p",
			modules: []string{`package test
			p if {
				x = input.foo
				every y in input.ys { y = input.foo }
			}`},
			wantQueries: []string{`every __local0__1, __local1__1 in input.ys { __local1__1 = input.foo }; x1 = input.foo`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6027
			note:  "ref heads: \"double\" unification, single-value rule",
			query: "data.test.foo[input.a][input.b]",
			modules: []string{`package test
			foo.bar contains baz if {
				baz := "baz"
			}`},
			wantQueries: []string{`"bar" = input.a; "baz" = input.b`},
		},
		{
			note:  "general ref heads: \"triple\" unification, single-value rule",
			query: "data.test.foo[input.a][input.b][input.c]",
			modules: []string{`package test
			foo.bar[baz] contains bax if {
				baz := "baz"
				bax := "bax"
			}`},
			wantQueries: []string{`"bar" = input.a; "baz" = input.b; "bax" = input.c`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6027
			note:  "ref heads: \"double\" unification, multi-value rule",
			query: "data.test.foo[input.a][input.b]",
			modules: []string{`package test
			import future.keywords.contains
			foo.bar contains baz if {
				baz := "baz"
			}`},
			wantQueries: []string{`"bar" = input.a; "baz" = input.b`},
		},
		{
			note:  "general ref heads: \"triple\" unification, multi-value rule",
			query: "data.test.foo[input.a][input.b][input.c]",
			modules: []string{`package test
			import future.keywords.contains
			foo.bar[baz] contains bax if {
				baz := "baz"
				bax := "bax"
			}`},
			wantQueries: []string{`"bar" = input.a; "baz" = input.b; "bax" = input.c`},
		},
		{
			note:    "ref heads: unknown rule value",
			query:   "data.test.p.q[x]",
			shallow: false,
			modules: []string{`package test
			p.q[x] := y if {
				x := "foo"
				y := input.y
			}`},
			wantQueries: []string{`input.y; x = "foo"`},
		},
		{
			note:  "ref heads: unknown ref var, unknown rule value",
			query: "data.test.p.q[x]",
			modules: []string{`package test
			p.q[x] := y if {
				x := input.x
				y := input.y
			}`},
			wantQueries: []string{`x = input.x; input.y`},
		},
		{
			note:    "ref heads: unknown rule value, shallow inlining",
			query:   "data.test.p.q.r[x]",
			shallow: true,
			modules: []string{`package test
			p.q.r.s := y if {
				y := input.y
			}`},
			wantQueries: []string{`data.partial.test.p.q.r.s = x_term_0_0; x_term_0_0; x = "s"`},
			wantSupport: []string{`package partial.test
			p.q.r.s = __local0__1 if {
				__local0__1 = input.y
			}`},
		},
		{
			note:    "ref heads: unknown rule value, part-way query, shallow inlining",
			query:   "y = data.test.p.q[x]",
			shallow: true,
			modules: []string{`package test
			p.q.r.s := y if {
				y := input.y
			}`},
			wantQueries: []string{`data.test.p.q.r = y; x = "r"`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6094
			note:    "ref heads: ref var, unknown rule value, shallow inlining",
			query:   "data.test.p.q[x]",
			shallow: true,
			modules: []string{`package test
			p.q[x] := y if {
				x := "foo"
				y := input.y
			}`},
			wantQueries: []string{`data.partial.test.p.q[x] = x_term_0_0; x_term_0_0`},
			wantSupport: []string{`package partial.test.p.q
			foo = __local1__1 if {
				__local1__1 = input.y
			}`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6094
			note:    "ref heads: unknown ref var, unknown rule value, shallow inlining",
			query:   "data.test.p.q[x]",
			shallow: true,
			modules: []string{`package test
			p.q[x] := y if {
				x := input.x
				y := input.y
			}`},
			wantQueries: []string{`data.partial.test.p.q[x] = x_term_0_0; x_term_0_0`},
			wantSupport: []string{`package partial.test.p
			q[__local0__1] = __local1__1 if {
				__local0__1 = input.x
				__local1__1 = input.y
			}`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6094
			note:    "ref heads: unknown ref var, unknown rule value, shallow inlining",
			query:   "data.test.p.q.r.s[x]",
			shallow: true,
			modules: []string{`package test
			p.q.r.s[x] := y if {
				x := input.x
				y := input.y
			}`},
			wantQueries: []string{`data.partial.test.p.q.r.s[x] = x_term_0_0; x_term_0_0`},
			wantSupport: []string{`package partial.test.p.q.r
			s[__local0__1] = __local1__1 if {
				__local0__1 = input.x
				__local1__1 = input.y
			}`},
		},
		{ // https://github.com/open-policy-agent/opa/issues/6094
			note:    "ref heads, partial set: unknown key, shallow inlining",
			query:   "data.test.p.q[x]",
			shallow: true,
			modules: []string{`package test
			import future.keywords.contains
			p.q contains y if {
				y := input.y
			}`},
			wantQueries: []string{`data.partial.test.p.q[x] = x_term_0_0; x_term_0_0`},
			wantSupport: []string{`package partial.test.p
			q contains __local0__1 if {
				__local0__1 = input.y
			}`},
		},
		{
			note:  "ref heads: special characters in ref var",
			query: `data.test.p.q[input.z]`,
			modules: []string{`package test
			p.q["foo/bar"][x] if {
				x := "baz"
				input.x == input.y
			}`},
			wantQueries: []string{`"foo/bar" = input.z; data.partial.test.p.q["foo/bar"]`},
			wantSupport: []string{`package partial.test.p
			q["foo/bar"].baz = true if {
				input.x = input.y
			}`},
		},
		{
			note:  "ref heads: special characters in ref var (multiple)",
			query: `data.test.p.q[input.a][input.b]`,
			modules: []string{`package test
			p.q["do/re"]["mi/fa"][x] if {
				x := "baz"
				input.x == input.y
			}`},
			wantQueries: []string{`"do/re" = input.a; "mi/fa" = input.b; data.partial.test.p.q["do/re"]["mi/fa"]`},
			wantSupport: []string{`package partial.test.p
			q["do/re"]["mi/fa"].baz = true if {
				input.x = input.y
			}`},
		},
		{
			note:                     "nondeterministic builtin time.now_ns() properly initiated",
			query:                    "data.test.p",
			nondeterministicBuiltins: true,
			modules: []string{`package test
			p if time.now_ns() > 0`,
			},
			wantQueries: []string{""}, // unconditional true
		},

		{
			note:  "default function, result not collected (non-false default value)",
			query: "data.test.p = true",
			modules: []string{`package test
					default f(x) := true # return true if x.size is undefined
					f(x) if {
						x.size < 100
					}
					p if {
						f(input.x)
					}
				`},
			wantQueries: []string{"data.partial.test.f(input.x)"},
			wantSupport: []string{
				`package partial.test
				
				default f(__local0__3) = true
				f(__local1__2) = true if { __local2__2 = __local1__2.size; lt(__local2__2, 100) }`,
			},
		},
		{
			note:  "default function, result not collected (false default value)",
			query: "data.test.p = true",
			modules: []string{`package test
					default f(x) := false
					f(x) if {
						x.size < 100
					}
					p if {
						f(input.x)
					}
				`},
			wantQueries: []string{"lt(input.x.size, 100)"},
		},
		{
			note:  "default function, result comparison (same as default)",
			query: "data.test.p = true",
			modules: []string{`package test
					default f(x) := true # return true if x.size is undefined
					f(x) if {
						x.size < 100
					}
					p if {
						f(input.x) == true
					}
				`},
			wantQueries: []string{"data.partial.test.f(input.x, true)"},
			wantSupport: []string{
				`package partial.test
				
				default f(__local0__3) = true
				f(__local1__2) = true if { __local3__2 = __local1__2.size; lt(__local3__2, 100) }`,
			},
		},
		{
			note:  "default function, result comparison (not same as default)",
			query: "data.test.p = true",
			modules: []string{`package test
					default f(x) := true # return true if x.size is undefined
					f(x) := y if {
						y := x.size < 100
					}
					p if {
						f(input.x) == false
					}
				`},
			wantQueries: []string{"data.partial.test.f(input.x, false)"},
			wantSupport: []string{
				`package partial.test
				
				default f(__local0__3) = true
				f(__local1__2) = __local2__2 if { __local5__2 = __local1__2.size; lt(__local5__2, 100, __local3__2); __local2__2 = __local3__2 }`,
			},
		},
		{
			note:  "default function, saved result",
			query: "data.test.p = x",
			modules: []string{`package test
					default f(x) := true # return true if x.size is undefined
					f(x) if {
						x.size < 100
					}
					p := x if {
						x := f(input.x)
					}
				`},
			wantQueries: []string{"data.partial.test.f(input.x, x)"},
			wantSupport: []string{
				`package partial.test
				
				default f(__local0__3) = true
				f(__local1__2) = true if { __local4__2 = __local1__2.size; lt(__local4__2, 100) }`,
			},
		},
		{
			// This test case is redundant, but serves as a counter example to the test above.
			// Inlining can happen as there is no default function to consider
			note:  "default function (no default)",
			query: "data.test.p = true",
			modules: []string{`package test
					f(x) if {
						x.size < 100
					}
					p if {
						f(input)
					}
				`},
			wantQueries: []string{"lt(input.size, 100)"},
		},
		{
			note:  "default function, shallow inlining",
			query: "data.test.p = true",
			modules: []string{`package test
					default f(x) := true # return true if x.size is undefined
					f(x) if {
						x.size < 100
					}
					p if {
						f(input)
					}
				`},
			shallow:     true,
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{
				`package partial.test
					
					p = true if { __local3__1 = input; data.partial.test.f(__local3__1) }
					default f(__local0__3) = true
					f(__local1__2) = true if { __local2__2 = __local1__2.size; lt(__local2__2, 100) }`,
			},
		},

		// Default rule values should be inlined if only definition
		{
			note:  "default rule inlining, sole default rule (boolean false), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := false
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, sole default rule (boolean false), result value unification (true)",
			query: "data.test.q = true",
			modules: []string{`package test
					default q := false
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, sole default rule (boolean false), result value comparison (true)",
			query: "data.test.q == true",
			modules: []string{`package test
					default q := false
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, sole default rule (boolean false), result value unification (false)",
			query: "data.test.q = false",
			modules: []string{`package test
					default q := false
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, sole default rule (boolean false), result value comparison (false)",
			query: "data.test.q == false",
			modules: []string{`package test
					default q := false
				`},
			wantQueries: []string{""}, // unconditionally true
		},

		{
			note:  "default rule inlining, sole default rule (boolean true), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := true
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, sole default rule (boolean true), result value comparison (true)",
			query: "data.test.q == true",
			modules: []string{`package test
					default q := true
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, sole default rule (boolean true), result value comparison (false)",
			query: "data.test.q == false",
			modules: []string{`package test
					default q := true
				`},
			wantQueries: []string{}, // unconditionally false
		},

		{
			note:  "default rule inlining, sole default rule (int), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := 42
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, sole default rule (int), result value comparison (same value)",
			query: "data.test.q == 42",
			modules: []string{`package test
					default q := 42
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, sole default rule (int), result value comparison (different value)",
			query: "data.test.q == 40",
			modules: []string{`package test
					default q := 42
				`},
			wantQueries: []string{}, // unconditionally false
		},

		// Default rule values should be inlined if all other rules fail
		{
			note:  "default rule inlining, default rule (boolean false), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := false

					q if { false }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (boolean true), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := true

					q := false if { false }
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, default rule (boolean false), result value unification (true)",
			query: "data.test.q = true",
			modules: []string{`package test
					default q := false

					q if { false }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (boolean false), result value unification (false)",
			query: "data.test.q = false",
			modules: []string{`package test
					default q := false

					q if { false }
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, default rule (boolean false), result value comparison (true)",
			query: "data.test.q == true",
			modules: []string{`package test
					default q := false

					q if { false }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (boolean false), result value comparison (false)",
			query: "data.test.q == false",
			modules: []string{`package test
					default q := false

					q if { false }
				`},
			wantQueries: []string{""}, // unconditionally true
		},

		{
			note:  "default rule inlining, default rule (int), result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := 42

					q := 1 if { false }
				`},
			wantQueries: []string{""}, // unconditionally true (42 != false)
		},
		{
			note:  "default rule inlining, default rule (int), result value unification (different value)",
			query: "data.test.q = 1",
			modules: []string{`package test
					default q := 42

					q := 1 if { false }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (int), result value unification (same value)",
			query: "data.test.q = 42",
			modules: []string{`package test
					default q := 42

					q := 1 if { false }
				`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:  "default rule inlining, default rule (int), result value comparison (different value)",
			query: "data.test.q == 1",
			modules: []string{`package test
					default q := 42

					q := 1 if { false }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (int), result value comparison (same value)",
			query: "data.test.q == 42",
			modules: []string{`package test
					default q := 42

					q := 1 if { false }
				`},
			wantQueries: []string{""}, // unconditionally true
		},

		{
			note:  "default rule inlining, default rule (boolean false), unknowns in undefined rule, result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
						false 
					}
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining, default rule (boolean false), unknowns in undefined rule, result value unification (true)",
			query: "data.test.q = true",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
						false 
					}
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note: "default rule inlining, default rule (boolean false), unknowns in undefined rule, result value comparison (true)",
			// Compiled query:
			// __localq0__ = data.test.q; equal(__localq0__, true)
			query: "data.test.q == true",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
						false 
					}
				`},
			// at eval-time of data.test.q, we don't know that __localq0__ is later compared with 'true' and support generation is superfluous.
			// Can possibly be optimized into a no-support state by updating the compiler for this condition.
			// E.g. for scalar values, replace equality (==) with unification (=): 'data.test.q == true' -> 'data.test.q = true'
			wantQueries: []string{"data.partial.test.q == true"},
			wantSupport: []string{`package partial.test
					default q = false
				`},
		},
		{
			note: "default rule inlining, default rule (boolean false), unknowns in rule undefined, result value comparison (false)",
			// Compiled query:
			// __localq0__ = data.test.q; equal(__localq0__, false)
			query: "data.test.q == false",
			modules: []string{`package test
					default q := false

					q if { 
						input.x == 7
						false 
					}
				`},
			wantQueries: []string{"data.partial.test.q == false"},
			wantSupport: []string{`package partial.test
					default q = false
				`},
		},

		{
			note:  "default rule inlining, default rule (boolean false), unknowns in rule, result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
					}
				`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining, default rule (boolean false), unknowns in rule, result value unification (true)",
			query: "data.test.q = true",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
					}
				`},
			wantQueries: []string{"input.x = 7"},
		},

		{
			note:  "default rule inlining, default rule (boolean true), unknowns in rule, result value presence",
			query: "data.test.q",
			modules: []string{`package test
					default q := true

					q := false if {
						input.x == 7
					}
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q"},
			wantSupport: []string{`package partial.test
					default q = true

					q = false if {
						input.x = 7
					}
				`},
		},
		{
			note:  "default rule inlining, default rule (boolean true), unknowns in rule, result value unification (true)",
			query: "data.test.q = true",
			modules: []string{`package test
					default q := true

					q := false if {
						input.x == 7
					}
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q = true"},
			wantSupport: []string{`package partial.test
					default q = true

					q = false if {
						input.x = 7
					}
				`},
		},
		{
			note:  "default rule inlining, default rule (boolean true), unknowns in rule, result value unification (false)",
			query: "data.test.q = false",
			modules: []string{`package test
					default q := true

					q := false if {
						input.x == 7
					}
				`},
			// Default rule is inconsequential
			wantQueries: []string{"input.x = 7"},
		},
		{
			note: "default rule inlining, default rule (boolean false), unknowns in rule, result value comparison (true)",
			// Compiled query:
			// __localq0__ = data.test.q; equal(__localq0__, true)
			query: "data.test.q == true",
			modules: []string{`package test
					default q := false

					q if {
						input.x == 7
					}
				`},
			wantQueries: []string{"data.partial.test.q == true"},
			wantSupport: []string{`package partial.test
					default q = false

					q = true if {
						input.x = 7
					}
				`},
		},

		// indirect calls

		{
			note:  "default rule inlining (boolean false), indirect, unknowns in rule, result value presence",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q
					}
					
					default q := false
					
					q := true if { input.x = 7 }
				`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining (boolean false), indirect, unknowns in rule, result value unification (true)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = true
					}
					
					default q := false
					
					q := true if { input.x = 7 }
				`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining (boolean false), indirect, unknowns in rule, result value unification (false)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = false
					}
					
					default q := false
					
					q := true if { input.x = 7 }
				`},
			wantQueries: []string{"data.partial.test.q = false"},
			wantSupport: []string{`package partial.test
					default q = false
					q = true if { input.x = 7 }
				`},
		},
		{
			note:  "default rule inlining (boolean false), indirect, unknowns in rule, result value comparison (true)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q == true
					}
					
					default q := false
					
					q := true if { input.x = 7 }
				`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining (boolean false), indirect, unknowns in rule, result value comparison (false)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q == false
					}
					
					default q := false
					
					q := true if { input.x = 7 }
				`},
			wantQueries: []string{"data.partial.test.q = false"},
			wantSupport: []string{`package partial.test
					default q = false
					q = true if { input.x = 7 }
				`},
		},

		{
			note:  "default rule inlining (boolean true), indirect, unknowns in rule, result value presence",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q
					}
					
					default q := true
					
					q := false if { input.x = 7 }
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q"},
			wantSupport: []string{`package partial.test
					q = false if { input.x = 7 }
					default q = true
				`},
		},
		{
			note:  "default rule inlining (boolean true), indirect, unknowns in rule, result value unification (true)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = true
					}
					
					default q := true
					
					q := false if { input.x = 7 }
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q = true"},
			wantSupport: []string{`package partial.test
					q = false if { input.x = 7 }
					default q = true
				`},
		},
		{
			note:  "default rule inlining (boolean true), indirect, unknowns in rule, result value comparison (true)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q == true
					}
					
					default q := true
					
					q := false if { input.x = 7 }
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q = true"},
			wantSupport: []string{`package partial.test
					q = false if { input.x = 7 }
					default q = true
				`},
		},

		{
			note:  "default rule inlining (int), indirect, unknowns in rule, result value presence",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q
					}
					
					default q := 42
					
					q := 1 if { input.x = 7 }
				`},
			// Default rule is not inconsequential, support module must be generated
			wantQueries: []string{"data.partial.test.q"},
			wantSupport: []string{`package partial.test
					q = 1 if { input.x = 7 }
					default q = 42
				`},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in rule, result value unification (value eq non-default rule)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = 1
					}
					
					default q := 42
					
					q := 1 if { input.x = 7 }
				`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in rule, result value unification (value eq default rule)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = 42
					}
					
					default q := 42
					
					q := 1 if { input.x = 7 }
				`},
			wantQueries: []string{"data.partial.test.q = 42"},
			wantSupport: []string{`package partial.test
					q = 1 if { input.x = 7 }
					default q = 42
				`},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in rule, result value unification (value eq no rule)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = 20
					}
					
					default q := 42
					
					q := 1 if { input.x = 7 }
				`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in rule, var result, result value unification",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = 20
					}
					
					default q := 42
					
					q := x if { input.x = 7; x := input.y }
				`},
			wantQueries: []string{"input.x = 7; 20 = input.y"},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in rule, var result, result value unification (value eq default rule)",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						q = 42
					}
					
					default q := 42
					
					q := x if {
						input.x = 7
						x := input.y 
					}
				`},
			wantQueries: []string{"data.partial.test.q = 42"},
			wantSupport: []string{`package partial.test
					default q = 42
					q = __local0__2 if { 
						input.x = 7
						__local0__2 = input.y 
					}
				`},
		},

		{
			note:  "default rule inlining (int), indirect, unknowns in multiple rules, result value presence",
			query: "data.test.p",
			modules: []string{`package test
						p if {
							q
						}
						
						default q := 40
						
						q := 41 if { input.x = 6 }
						q := 42 if { input.x = 7 }
						q := 43 if { input.x = 8 }
					`},
			wantQueries: []string{"data.partial.test.q"}, // Should be unconditionally true?
			wantSupport: []string{`package partial.test
					default q = 40
					q = 41 if { input.x = 6 }
					q = 42 if { input.x = 7 }
					q = 43 if { input.x = 8 }
				`},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in multiple rules, result value unification (same as default rule)",
			query: "data.test.p",
			modules: []string{`package test
						p if {
							q = 40
						}
						
						default q := 40
						
						q := 41 if { input.x = 6 }
						q := 42 if { input.x = 7 }
						q := 43 if { input.x = 8 }
					`},
			wantQueries: []string{"data.partial.test.q = 40"},
			wantSupport: []string{`package partial.test
					default q = 40
					q = 41 if { input.x = 6 }
					q = 42 if { input.x = 7 }
					q = 43 if { input.x = 8 }
				`},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in multiple rules, result value unification (same as rule)",
			query: "data.test.p",
			modules: []string{`package test
						p if {
							q = 42
						}
						
						default q := 40
						
						q := 41 if { input.x = 6 }
						q := 42 if { input.x = 7 }
						q := 43 if { input.x = 8 }
					`},
			wantQueries: []string{"input.x = 7"},
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in multiple rules, result value unification (same as no rule)",
			query: "data.test.p",
			modules: []string{`package test
						p if {
							q = 44
						}
						
						default q := 40
						
						q := 41 if { input.x = 6 }
						q := 42 if { input.x = 7 }
						q := 43 if { input.x = 8 }
					`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:  "default rule inlining (int), indirect, unknowns in multiple rules, var result, result value unification",
			query: "data.test.p",
			modules: []string{`package test
						p if {
							q = 44
						}
						
						default q := 40
						
						q := 41 if { input.x = 6 }
						q := x if { input.x = 7; x := input.y }
						q := x if { input.x = 8; x := input.y }
					`},
			wantQueries: []string{
				"input.x = 7; 44 = input.y",
				"input.x = 8; 44 = input.y",
			},
		},

		{ // Regression test for https://github.com/open-policy-agent/opa/issues/1418
			note:  "regression, good",
			query: "data.x.p_good",
			modules: []string{`package x

p_bad if {
    q
}

p_good if {
    q == true
}

default q := false

q if { input.x = 7 }`},
			wantQueries: []string{"input.x = 7"},
		},
		{ // Regression test for https://github.com/open-policy-agent/opa/issues/1418
			note:  "regression, bad",
			query: "data.x.p_bad",
			modules: []string{`package x

p_bad if {
    q
}

p_good if {
    q == true
}

default q := false

q if { input.x = 7 }`},
			wantQueries: []string{"input.x = 7"},
		},

		// and/or baseline (no unknowns: truth-table)

		{
			note:            "and: no unknowns, both true",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					true and true
				}`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:            "and: no unknowns, lhs false",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					false and true
				}`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:            "and: no unknowns, rhs false",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					true and false
				}`},
			wantQueries: []string{}, // unconditionally false
		},
		{
			note:            "or: no unknowns, lhs true",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					true or false
				}`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:            "or: no unknowns, rhs true",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					false or true
				}`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:            "or: no unknowns, both true (single result)",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					true or true
				}`},
			wantQueries: []string{""}, // unconditionally true
		},
		{
			note:            "or: no unknowns, both false",
			logicalKeywords: true,
			query:           "data.test.p",
			modules: []string{`package test
				p if {
					false or false
				}`},
			wantQueries: []string{}, // unconditionally false
		},

		// and/or baseline (simple unknowns: save the whole expression)

		{
			note:            "and: unknown lhs only",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 and true
				}`},
			wantQueries: []string{`gt(input.x, 0)`},
		},
		{
			note:            "and: unknown rhs only",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					true and input.y > 0
				}`},
			wantQueries: []string{`gt(input.y, 0)`},
		},
		{
			note:            "and: unknowns in both",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 and input.y > 0
				}`},
			wantQueries: []string{`gt(input.x, 0); gt(input.y, 0)`},
		},
		{
			note:            "or: unknown lhs only",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 or false
				}`},
			wantQueries: []string{`gt(input.x, 0)`},
		},
		{
			note:            "or: unknown rhs only",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					false or input.y > 0
				}`},
			wantQueries: []string{`gt(input.y, 0)`},
		},
		{
			note:            "or: known operand true",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				on := true
				p if {
					on or input.x > 0
				}`},
			wantQueries: []string{``},
		},
		{
			note:            "and: known operand false",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				off := false
				p if {
					input.x > 0 and off
				}`},
		},
		{
			note:            "or: known operand, unknown operand with locals",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				off := false
				p if {
					off or { y := input.y; y > 1 }
				}`},
			wantQueries: []string{`gt(input.y, 1)`},
		},
		{
			note:            "and: with on the logical expression",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					(input.x > data.test.limit and input.y > 0) with data.test.limit as 3
				}`},
			// The with applies to every expression of the operands.
			wantQueries: []string{`gt(input.x, 3) with data.test.limit as 3; gt(input.y, 0) with data.test.limit as 3`},
		},
		{
			note:            "or: unknowns in both",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 or input.y > 0
				}`},
			wantQueries: []string{`gt(input.x, 0) or gt(input.y, 0)`},
		},
		// Baseline does NOT simplify even when one operand is statically true
		{
			note:            "or: unknown lhs, rhs known-true",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 or true
				}`},
			wantQueries: []string{``},
		},
		{
			note:            "and: unknown lhs, rhs known-true",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.x > 0 and true
				}`},
			wantQueries: []string{`gt(input.x, 0)`},
		},

		// nested chains, data-ref unknowns, multi-expr explicit bodies
		{
			note:            "and: nested left-leaning, all unknown",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.a > 0 and input.b > 0 and input.c > 0
				}`},
			wantQueries: []string{`gt(input.a, 0); gt(input.b, 0); gt(input.c, 0)`},
		},
		{
			note:            "or: nested left-leaning, all unknown",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					input.a > 0 or input.b > 0 or input.c > 0
				}`},
			wantQueries: []string{`gt(input.a, 0) or gt(input.b, 0) or gt(input.c, 0)`},
		},
		{
			note:            "and: mixed data and input unknowns",
			logicalKeywords: true,
			unknowns:        []string{"input", "data.foo"},
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					data.foo.x > 0 and input.y > 0
				}`},
			wantQueries: []string{`gt(data.foo.x, 0); gt(input.y, 0)`},
		},
		{
			note:            "and: explicit body multi-expr, unknowns inside",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					{ input.x > 0; input.x < 10 } and true
				}`},
			wantQueries: []string{`gt(input.x, 0); lt(input.x, 10)`},
		},

		{
			note:            "and (every): unknown inside",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					{ x := input.x; every i in x { i in x; i < input.y } } and true 
				}`},
			wantQueries: []string{`every __local1__1, __local2__1 in input.x { internal.member_2(__local2__1, input.x); __local4__1 = input.y; lt(__local2__1, __local4__1) }`},
		},
		{
			note:            "or (every): unknown inside",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					{ x := input.x; every i in x { i in x; i < input.y } } or true 
				}`},
			wantQueries: []string{``},
		},

		// comprehensions inside and/or operand bodies
		{
			note:            "and: rhs set comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					true and { y := input.y; {z | z := input.z; z < x; z > y} }
				}`},
			wantQueries: []string{`{__local2__1 | __local2__1 = input.z; lt(__local2__1, input.x); gt(__local2__1, input.y)} = x_term_3_11; x_term_3_11; __local1__1 = input.y; __local0__1 = input.x`},
		},
		{
			note:            "and: lhs set comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					{ y := input.y; {z | z := input.z; z < x; z > y} } and true
				}`},
			wantQueries: []string{`{__local2__1 | __local2__1 = input.z; lt(__local2__1, input.x); gt(__local2__1, input.y)} = x_term_2_11; x_term_2_11; __local1__1 = input.y; __local0__1 = input.x`},
		},
		{
			note:            "or: rhs set comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					false or { y := input.y; {z | z := input.z; z < x; z > y} }
				}`},
			wantQueries: []string{`{__local2__1 | __local2__1 = input.z; lt(__local2__1, input.x); gt(__local2__1, input.y)} = x_term_3_11; x_term_3_11; __local1__1 = input.y; __local0__1 = input.x`},
		},
		{
			note:            "or: lhs set comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					{ y := input.y; {z | z := input.z; z < x; z > y} } or false
				}`},
			wantQueries: []string{`{__local2__1 | __local2__1 = input.z; lt(__local2__1, input.x); gt(__local2__1, input.y)} = x_term_2_11; x_term_2_11; __local1__1 = input.y; __local0__1 = input.x`},
		},
		{
			note:            "and: rhs array comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					true and { y := input.y; [z | z := input.z; z < x; z > y] }
				}`},
			wantQueries: []string{`[__local2__1 | __local2__1 = input.z; lt(__local2__1, input.x); gt(__local2__1, input.y)] = x_term_3_11; x_term_3_11; __local1__1 = input.y; __local0__1 = input.x`},
		},
		{
			note:            "or: lhs object comp, cross-scope vars",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					x := input.x
					{ y := input.y; {k: v | k := input.k; v := x; v != y} } or false
				}`},
			wantQueries: []string{`{__local2__1: __local3__1 | __local2__1 = input.k; __local3__1 = input.x; neq(__local3__1, input.y)} = x_term_2_11; x_term_2_11; __local1__1 = input.y; __local0__1 = input.x`},
		},

		// and/or nested inside other outer constructs
		{
			note:            "every: body contains and with unknowns",
			logicalKeywords: true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					every x in [1, 2, 3] { x > 0 and x > input }
				}`},
			wantQueries: []string{`gt(1, input); gt(2, input); gt(3, input)`},
		},
		{
			note:            "array comprehension: body contains or with unknowns",
			logicalKeywords: true,
			query:           "data.test.p = x",
			modules: []string{`package test
				p := [n | n = input.xs[i]; n > 0 or n < 0]`},
			wantQueries: []string{`x = [n1 | n1 = input.xs[i1]; gt(n1, 0) or lt(n1, 0)]`},
		},
		{
			note:            "set comprehension: body contains or with unknowns",
			logicalKeywords: true,
			query:           "data.test.p = x",
			modules: []string{`package test
				p := {n | n = input.xs[i]; n > 0 or n < 0}`},
			wantQueries: []string{`x = {n1 | n1 = input.xs[i1]; gt(n1, 0) or lt(n1, 0)}`},
		},
		{
			note:            "object comprehension: body contains and with unknowns",
			logicalKeywords: true,
			query:           "data.test.p = x",
			modules: []string{`package test
				p := {k: v | v := input[k]; v > 0 and v < 10}`},
			wantQueries: []string{`x = {k1: __local0__1 | __local0__1 = input[k1]; gt(__local0__1, 0); lt(__local0__1, 10)}`},
		},
		{
			note:            "object comprehension: body contains explicit and with unknowns",
			logicalKeywords: true,
			query:           "data.test.p = x",
			modules: []string{`package test
				p := {k: v | v := input[k]; { v > 0 } and { v < 10 }}`},
			wantQueries: []string{`x = {k1: __local0__1 | __local0__1 = input[k1]; { gt(__local0__1, 0) } and { lt(__local0__1, 10) }}`},
		},

		// copy-propagation
		{
			note:            "copy propagation: and safety needs extra expr",
			logicalKeywords: true,
			query:           `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = data.y[c]
				  x.z = 1 and x.z != 2
				}
				`,
			},
			unknowns: []string{`data.y`},
			wantQueries: []string{
				`data.y[c1].z = 1; neq(data.y[c1].z, 2)`,
			},
		},
		{
			note:            "copy propagation: or safety needs extra expr",
			logicalKeywords: true,
			query:           `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = data.y[c]
				  x.z = 1 or x.z = 2
				}
				`,
			},
			unknowns: []string{`data.y`},
			// Copy-prop inlines x1 into both operand bodies — unlike the `and`
			// case above, both operands are plain `=` so there's no rewrite
			// barrier — but still re-adds the binding at body level.
			wantQueries: []string{
				`{ data.y[c1].z = 1 } or { data.y[c1].z = 2 }`,
			},
		},
		{
			note:            "copy propagation: and safety needs extra expr - no live var overlap",
			logicalKeywords: true,
			query:           `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = input.y[c]
				  x.z = 1 and x.z != 2
				}
				`,
			},
			unknowns: []string{`input.y`},
			wantQueries: []string{
				`input.y[c1].z = 1; neq(input.y[c1].z, 2)`,
			},
		},
		{
			note:     "unknown sub-path: enumerating input may hit the unknown key",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				p if {
				  some k
				  input[k] == 1
				}
				`,
			},
			wantQueries: []string{`input.x = 1`},
		},
		{
			// Control for the case above: a known key already satisfies the body, so
			// p holds whatever input.x is -- an empty (true) disjunct beside the saved one.
			note:     "unknown sub-path: known key satisfies the body",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				p if {
				  some k
				  input[k] > 0
				}
				`,
			},
			wantQueries: []string{``, `input.x > 0`},
		},
		{
			// The unknown key is present in the concrete input: its value must be
			// ignored, and the branch saved once, not twice.
			note:     "unknown sub-path: concrete input carries the unknown key",
			query:    `data.test.p = true`,
			input:    `{"x": 5, "y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				p if {
				  some k
				  input[k] == 5
				}
				`,
			},
			wantQueries: []string{`input.x = 5`},
		},
		{
			// Two unknowns below the same key contribute "x" once, not twice.
			note:     "unknown sub-path: two unknowns share a parent key",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x.a`, `input.x.b`},
			modules: []string{
				`package test

				p if {
				  some k
				  input[k].a == 1
				}
				`,
			},
			wantQueries: []string{`input.x.a = 1`},
		},
		{
			note:     "unknown sub-path: ground key that misses the unknown is still evaluated",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				p if input.y == 2
				`,
			},
			wantQueries: []string{``},
		},
		{
			// A bound key is as good as a constant: k = "y" cannot hit input.x.
			note:     "unknown sub-path: key bound to a constant that misses the unknown",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				p if {
				  k := "y"
				  input[k] == 2
				}
				`,
			},
			wantQueries: []string{``},
		},
		{
			// Wildcard at position 1 matches, but ground "b" and "a" at position 2 differ.
			note:     "unknown sub-path: ground position past the wildcard rules out the overlap",
			query:    `data.test.p = true`,
			input:    `{"y": {"b": 2}}`,
			unknowns: []string{`input.x.a`},
			modules: []string{
				`package test

				p if input[k].b == 1
				`,
			},
			wantQueries: []string{},
		},
		{
			// Nested unknown, wildcard at the same depth as the unknown leaf.
			note:     "unknown sub-path: nested, wildcard at the depth of the unknown leaf",
			query:    `data.test.p = true`,
			input:    `{"x": {"z": 3}}`,
			unknowns: []string{`input.x.y`},
			modules: []string{
				`package test

				p if {
				  some k
				  input.x[k] == 1
				}
				`,
			},
			wantQueries: []string{`input.x.y = 1`},
		},
		{
			// Wildcard above the unknown: the walk must continue past it to decide.
			note:     "unknown sub-path: nested, wildcard above a matching ground position",
			query:    `data.test.p = true`,
			input:    `{"x": {"z": 3}}`,
			unknowns: []string{`input.x.y`},
			modules: []string{
				`package test

				p if {
				  some k
				  input[k].y == 1
				}
				`,
			},
			wantQueries: []string{`input.x.y = 1`},
		},
		{
			// Ground sibling of the unknown leaf: input.x.z is fully known.
			note:     "unknown sub-path: nested, ground sibling of the unknown leaf",
			query:    `data.test.p = true`,
			input:    `{"x": {"z": 3}}`,
			unknowns: []string{`input.x.y`},
			modules: []string{
				`package test

				p if input.x.z == 1
				`,
			},
			wantQueries: []string{},
		},
		{
			note:     "unknown sub-path: enumerating data may hit the unknown key",
			query:    `data.test.p = true`,
			data:     `{"foo": {"y": 2}}`,
			unknowns: []string{`data.foo.x`},
			modules: []string{
				`package test

				p if {
				  some k
				  data.foo[k] == 1
				}
				`,
			},
			wantQueries: []string{`data.foo[__local0__1] = 1`},
		},
		{
			// The with value rebuilds input by iterating it, so it cannot be evaluated
			// to a document here: input_copy becomes a support module instead.
			note:     "unknown sub-path: with value reconstructed by enumeration",
			query:    `data.test.p = true`,
			input:    `{"y": 2}`,
			unknowns: []string{`input.x`},
			modules: []string{
				`package test

				input_copy[k] := v if some k, v in input

				p if data.inner.q == true with input as input_copy
				`,
				`package inner

				q if input.x == 1
				`,
			},
			wantQueries: []string{`data.inner.q = true with input as data.partial.test.input_copy`},
			wantSupport: []string{
				`package partial.test.input_copy

				x = __local1__2 if input.x = __local1__2

				y = 2
				`,
			},
		},
		{
			note:     "unknown sub-path: enumerated array element with an unknown field",
			query:    `data.test.p = true`,
			input:    `{"rs": [{"name": null}, {"name": "b"}]}`,
			unknowns: []string{`input.rs[0].name`},
			modules: []string{
				`package test

				p if {
				  some r in input.rs
				  r.name == "a"
				}
				`,
			},
			wantQueries: []string{`input.rs[0].name = "a"`},
		},
		{
			note:     "unknown sub-path: enumerated object value with an unknown field, negated",
			query:    `data.test.p = true`,
			input:    `{"rs": {"x": {"name": null}, "y": {"name": "b"}}}`,
			unknowns: []string{`input.rs.x.name`},
			modules: []string{
				`package test

				has_a if {
				  some r in input.rs
				  r.name == "a"
				}

				p if not has_a
				`,
			},
			wantQueries: []string{`not input.rs.x.name = "a"`},
		},
		{
			// The sibling element holds no unknown: its concrete value is used.
			note:     "unknown sub-path: enumerated element without an unknown is unified",
			query:    `data.test.p = true`,
			input:    `{"rs": [{"name": null}, {"name": "b"}]}`,
			unknowns: []string{`input.rs[0].name`},
			modules: []string{
				`package test

				p if {
				  some r in input.rs
				  r.name == "b"
				}
				`,
			},
			wantQueries: []string{``, `input.rs[0].name = "b"`},
		},
	}
}

// TestTopDownPartialEvalLoopback holds the cases that need a loopback listener,
// so the rest of the partial evaluation tests run where binding a port is not allowed.
func TestTopDownPartialEvalLoopback(t *testing.T) {
	t.Parallel()

	tests := []partialEvalTestCase{
		{
			note:                     "nondeterministic builtin evaluated in PE",
			query:                    "data.test.p",
			unknowns:                 []string{"input.x"},
			input:                    `{"a": 2}`,
			nondeterministicBuiltins: true,
			modules: []string{fmt.Sprintf(`package test
			p if input.x == http.send({"method": "POST", "url": "%s", "body": input.a}).body.p`, testserver().URL),
			},
			wantQueries: []string{`"x" = input.x`},
		},
		{
			// $ref is dereferenced at evaluation time, so folding this during PE
			// would bake a remote answer into the residual. The URL is the local
			// test server so a regression fails here instead of hitting the network.
			note:     "nondeterministic builtin json.match_schema saved during PE",
			query:    "data.test.p",
			unknowns: []string{"input.x"},
			modules: []string{fmt.Sprintf(`package test
			p if {
				input.x == 1
				json.match_schema({"user": "jsmith"}, {"$ref": "%s"})
			}`, testserver().URL),
			},
			wantQueries: []string{fmt.Sprintf(`input.x = 1; json.match_schema({"user": "jsmith"}, {"$ref": "%s"})`, testserver().URL)},
		},
	}

	runPartialEvalTests(t, tests)
}

func runPartialEvalTests(t *testing.T, tests []partialEvalTestCase) {
	t.Helper()
	runPartialEvalTestsWith(t, tests, nil, false)
}

// runPartialEvalTestsWith compiles the test cases' modules with compile, if set.
// With moduloLocals, results are compared modulo the numbering of generated
// locals in each query and rule, and the order of rules that follows from it.
func runPartialEvalTestsWith(t *testing.T, tests []partialEvalTestCase, compile func(*testing.T, map[string]*ast.Module, ast.ParserOptions) *ast.Compiler, moduloLocals bool) {
	t.Helper()

	ctx := t.Context()

	for i := range tests {
		tc := &tests[i]
		popts := ast.ParserOptions{}
		if tc.logicalKeywords {
			popts.FutureKeywords = []string{"and", "or"}
		}

		params := fixtureParams{
			note:          tc.note,
			query:         tc.query,
			modules:       tc.modules,
			moduleASTs:    tc.moduleASTs,
			data:          tc.data,
			input:         tc.input,
			parserOptions: popts,
			compile:       compile,
		}

		prepareTest(ctx, t, params, func(ctx context.Context, t *testing.T, f fixture) {

			var save []string

			if tc.unknowns == nil {
				save = []string{"input"}
			} else {
				save = tc.unknowns
			}

			unknowns := make([]*ast.Term, len(save))
			for i, s := range save {
				unknowns[i] = ast.MustParseTerm(s)
			}

			disableInlining := make([]ast.Ref, len(tc.disableInlining))
			for i, s := range tc.disableInlining {
				disableInlining[i] = ast.MustParseRef(s)
			}

			var buf BufferTracer

			query := NewQuery(f.query).
				WithCompiler(f.compiler).
				WithStore(f.store).
				WithTransaction(f.txn).
				WithInput(f.input).
				WithTracer(&buf).
				WithUnknowns(unknowns).
				WithDisableInlining(disableInlining).
				WithSkipPartialNamespace(tc.skipPartialNamespace).
				WithShallowInlining(tc.shallow).
				WithNondeterministicBuiltins(tc.nondeterministicBuiltins)

			// Set genvarprefix so that tests can refer to vars in generated
			// expressions.
			query.genvarprefix = "x"

			partials, support, err := query.PartialRun(ctx)

			if err != nil {
				if buf != nil {
					PrettyTrace(os.Stdout, buf)
				}
				t.Fatal(err)
			}

			var expectedQueries []ast.Body

			if len(tc.wantQueryASTs) > 0 {
				expectedQueries = tc.wantQueryASTs
			} else {
				expectedQueries = make([]ast.Body, len(tc.wantQueries))
				for i := range tc.wantQueries {
					expectedQueries[i] = ast.MustParseBodyWithOpts(tc.wantQueries[i], popts)
				}
			}

			if moduloLocals {
				partials, expectedQueries = numberLocalsInBodies(partials), numberLocalsInBodies(expectedQueries)
			}
			queriesA, queriesB := bodySet(partials), bodySet(expectedQueries)
			if !queriesB.Equal(queriesA, tc.ignoreOrder) {
				missing := queriesB.Diff(queriesA, tc.ignoreOrder)
				extra := queriesA.Diff(queriesB, tc.ignoreOrder)
				t.Errorf("Partial evaluation results differ. Expected %d queries but got %d queries:\nMissing:\n%v\nExtra:\n%v", len(queriesB), len(queriesA), missing, extra)
			} else if len(partials) != len(expectedQueries) {
				// Equal() compares as sets, so it cannot see a query emitted twice.
				t.Errorf("Expected %d queries but got %d:\n%v", len(expectedQueries), len(partials), bodySet(partials))
			}

			var expectedSupport []*ast.Module
			if len(tc.wantSupportASTs) > 0 {
				expectedSupport = tc.wantSupportASTs
			} else {
				for i := range tc.wantSupport {
					expectedSupport = append(expectedSupport, ast.MustParseModuleWithOpts(tc.wantSupport[i], popts))
				}
			}
			if moduloLocals {
				support, expectedSupport = numberLocalsInModules(support), numberLocalsInModules(expectedSupport)
			}
			supportA, supportB := moduleSet(support), moduleSet(expectedSupport)
			if !supportA.Equal(supportB) {
				missing := supportB.Diff(supportA)
				extra := supportA.Diff(supportB)
				t.Errorf("Partial evaluation results differ. Expected %d modules but got %d:\nMissing:\n%v\nExtra:\n%v", len(supportB), len(supportA), missing, extra)
			}
		})
	}
}

func TestTopDownPartialEvalEnumerateBaseAndVirtualDocKeyOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	params := fixtureParams{
		note:  "enumerate base doc key shadowed by rule tree node once (#4787)",
		query: "data.test.p = x",
		data:  `{"x": {"a": {"n": 1}, "b": {"n": 2}}}`,
		modules: []string{
			`package test
			p contains k if { data.x[k] = input.y }`,
			`package x.a
			unrelated := 1`,
		},
	}

	prepareTest(ctx, t, params, func(ctx context.Context, t *testing.T, f fixture) {
		query := NewQuery(f.query).
			WithCompiler(f.compiler).
			WithStore(f.store).
			WithTransaction(f.txn).
			WithUnknowns([]*ast.Term{ast.MustParseTerm("input")})

		_, support, err := query.PartialRun(ctx)
		if err != nil {
			t.Fatal(err)
		}

		if len(support) != 1 {
			t.Fatalf("expected 1 support module, got %d: %v", len(support), support)
		}

		exp := ast.MustParseModule(`package partial.test

		p contains "a" if input.y = {"n": 1, "unrelated": 1}
		p contains "b" if input.y = {"n": 2}`)

		if len(support[0].Rules) != len(exp.Rules) {
			t.Fatalf("expected %d support rules, got %d:\n%v", len(exp.Rules), len(support[0].Rules), support[0])
		}

		for i := range exp.Rules {
			if !exp.Rules[i].Equal(support[0].Rules[i]) {
				t.Fatalf("expected support module:\n%v\n\ngot:\n%v", exp, support[0])
			}
		}
	})
}

func TestTopDownPartialEvalNegation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note                     string
		unknowns                 []string
		disableInlining          []string
		nondeterministicBuiltins bool
		shallow                  bool
		skipPartialNamespace     bool
		query                    string
		modules                  []string
		moduleASTs               []*ast.Module
		data                     string
		input                    string
		wantQueries              []string
		wantQueryASTs            []ast.Body
		wantSupport              []string
		wantSupportASTs          []*ast.Module
		ignoreOrder              bool
		notBodyOnly              bool
		legacyNotOnly            bool // skip the variant with v2 'not'
		logicalKeywords          bool // opt in to the and/or keywords
	}{
		{
			note:  "with+builtin+negation: when replacement has no unknowns (args, defs), save negated expr without replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test

				mock_count(_) = 100
				p if {
					not q with input.x as 1 with count as mock_count
				}

				q if {
					count([1,2,3]) = input.x
				}
			`},
			wantQueries: []string{"not data.partial.__mocks1__.test.q with input.x as 1"},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { 100 = input.x }
				`,
			},
		},
		{
			note:  "with+function+negation: when replacement has no unknowns (args, defs), save negated expr without replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test
				my_count(x) = count(x)
				mock_count(_) = 100
				p if {
					not q with input.x as 1 with my_count as mock_count
				}

				q if {
					my_count([1,2,3]) = input.x
				}
			`},
			wantQueries: []string{"not data.partial.__mocks1__.test.q with input.x as 1"},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { 100 = input.x }
				`,
			},
		},
		{
			note:  "with+builtin+negation: when replacement args have unknowns, save negated expr with replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test

				mock_count(_) = 100
				p if {
					not q with input.x as 1 with count as mock_count
				}

				q if {
					count(input.y) = input.x # unknown arg for mocked func
				}
			`},
			wantQueries: []string{"not data.partial.__mocks1__.test.q with input.x as 1"},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { data.partial.test.mock_count(input.y, __local1__3); __local1__3 = input.x }
				`,
				`
				package partial.test

				mock_count(__local0__4) = 100
				`,
			},
		},
		{
			note:  "with+function+negation: when replacement args have unknowns, save negated expr with replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test
				my_count(x) = count(x)
				mock_count(_) = 100
				p if {
					not q with input.x as 1 with my_count as mock_count
				}

				q if {
					my_count(input.y) = input.x # unknown arg for mocked func
				}
			`},
			wantQueries: []string{`not data.partial.__mocks1__.test.q with input.x as 1`},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { data.partial.test.mock_count(input.y, __local3__3); __local3__3 = input.x }
				`,
				`
				package partial.test

				mock_count(__local1__4) = 100
				`,
			},
		},
		{
			note:  "with+builtin+negation: when replacement defs have unknowns, save negated expr with replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test

				mock_count(_) = 100 if { input.y }
				mock_count(_) = 101 if { input.z }
				p if {
					not q with input.x as 1 with count as mock_count
				}

				q if {
					count([1]) = input.x # unknown arg for mocked func
				}
			`},
			wantQueries: []string{"not data.partial.__mocks1__.test.q with input.x as 1"},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { data.partial.test.mock_count([1], __local2__3); __local2__3 = input.x }
				`,
				`
				package partial.test

				mock_count(__local0__4) = 100 if { input.y = x_term_4_04; x_term_4_04 }
				mock_count(__local1__5) = 101 if { input.z = x_term_5_05; x_term_5_05 }
				`,
			},
		},
		{
			note:  "with+function+negation: when replacement defs have unknowns, save negated expr with replacement",
			query: "data.test.p = true",
			modules: []string{`
				package test
				my_count(x) = count(x)
				mock_count(_) = 100 if { input.y }
				mock_count(_) = 101 if { input.z }
				p if {
					not q with input.x as 1 with my_count as mock_count
				}

				q if {
					my_count([1]) = input.x # unknown arg for mocked func
				}
			`},
			wantQueries: []string{"not data.partial.__mocks1__.test.q with input.x as 1"},
			wantSupport: []string{
				`
				package partial.__mocks1__.test

				q if { data.partial.test.mock_count([1], __local4__3); __local4__3 = input.x }
				`,
				`
				package partial.test

				mock_count(__local1__4) = 100 if { input.y = x_term_4_04; x_term_4_04 }
				mock_count(__local2__5) = 101 if { input.z = x_term_5_05; x_term_5_05 }
				`,
			},
		},

		{
			note:  "copy propagation: negation safety",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if {
					input.x[i] = x
					not f(x)
				}

				f(x) if {
					input.y = x
				}`,
			},
			wantQueries: []string{
				"not input.y = x1; x1 = input.x[i1]",
			},
		},
		{
			note:  "copy propagation: negation safety needs extra expr",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = data.y[c]
				  x.z = 1
				  not x.z = 2
				}
				`,
			},
			unknowns: []string{`data.y`},
			wantQueries: []string{
				`data.y[c1].z = 1; not x1.z = 2; x1 = data.y[c1]`,
			},
		},
		{
			note:  "copy propagation: negation safety needs extra expr - no live var overlap",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = input.y[c]
				  x.z = 1
				  not x.z = 2
				}
				`,
			},
			unknowns: []string{`input.y`},
			wantQueries: []string{
				`input.y[c1].z = 1; not x1.z = 2; x1 = input.y[c1]`,
			},
		},
		{
			note:  "copy propagation: negation safety no extra expr",
			query: `data.test.p = true`,
			modules: []string{
				`package test

				p if {
				  x = data.y[c]
				  not x.z = 2
				}
				`,
			},
			unknowns: []string{`data.y`},
			wantQueries: []string{
				`not x1.z = 2; x1 = data.y[c1]`,
			},
		},

		{
			note:  "negation: inline compound",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { not q }
				q if { ((input.x + 7) / input.y) > 100 }`,
			},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{
				`package partial

				__not1_0_2__ if {
					((input.x + 7) / input.y) > 100
				}`,
			},
		},
		{
			note:  "negation: inline conjunction",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { not q }
				q if { a = input.x + 7; b = a / input.y; b > 100 }`,
			},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{
				`package partial

				__not1_0_2__ if {
					((input.x + 7) / input.y) > 100
				}`,
			},
		},
		{
			note:  "negation: every over unknown domain saved as support rule",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { not blocked }

				blocked if {
					every x in input.xs {
						x == 1
					}
				}`,
			},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{
				`package partial

				__not1_0_2__ = true if {
					every __local0__3, __local1__3 in input.xs {
						__local1__3 = 1
					}
				}`,
			},
		},
		{
			note:  "negation: inline safety",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					input.x = 1;					# no op
					not q;							# support
					not r;							# fail
					not s;							# inline (simple)
					input.z = [z]; z1 = z; t(z1)	# inline transitive
				}

				q if {
					input.a[i] = 1
				}

				r if { false }

				s if { input.y = 2 }

				t(z2) if {
					z2 = z3
					z3[0] = 1
				}
				`,
			},
			wantQueries: []string{
				`input.x = 1; not data.partial.__not1_1_2__; not input.y = 2; input.z = [z38]; z38[0] = 1`,
			},
			wantSupport: []string{
				`package partial

				__not1_1_2__ if {
					input.a[i3] = 1
				}`,
			},
		},
		{
			note:  "negation: support safety without args",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					q
					not r
				}

				q if {
					input.x[i] = a
					startswith(a, "foo")
				}

				r if {
					input.y[i] = 1
				}`,
			},
			wantQueries: []string{`startswith(input.x[i2], "foo"); not data.partial.__not1_1_3__`},
			wantSupport: []string{
				`package partial

				__not1_1_3__ if { input.y[i4] = 1 }`,
			},
		},
		{
			note:  "negation: support safety with args",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					input.x = x; not f(x)
				}

				f(x) if {
					input.y[i] = a
					sort(x, z)
					z[a] = 1
				}`,
			},
			wantQueries: []string{`not data.partial.__not1_1_2__(input.x); _ = input.x`},
			wantSupport: []string{`
				package partial

				__not1_1_2__(x1) if {
					sort(x1, z3)
					z3[input.y[i3]] = 1
				}
			`},
		},
		{
			note:  "negation: inline safety with live var",
			query: "input = x; not data.test.f(x)",
			modules: []string{
				`package test

				f(x) if {
					count(x) != 3
				}`,
			},
			wantQueries: []string{
				`input = x; not data.partial.__not0_1_1__(x)`,
			},
			wantSupport: []string{
				`package partial

				__not0_1_1__(x) if {
					count(x) != 3
				}`,
			},
		},
		{
			note:  "negation: inline namespacing",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					input = x; not f(x)
				}

				f(x) if {
					count(x) > 3
				}`,
			},
			wantQueries: []string{
				`not data.partial.__not1_1_2__(input)`,
			},
			wantSupport: []string{
				`package partial

				__not1_1_2__(x1) if { count(x1) > 3 }`,
			},
		},
		{
			note:  "negation: inline namespacing embedded",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					y = input.y
					z = y
					x = [z, 1]
					not f(x)
				}

				f(x) if {
					sum(x) > 3
				}`,
			},
			// 'y = input.y' is a presence check on 'input.y', which is retained by '_ = input.y'
			wantQueries: []string{
				`not data.partial.__not1_3_2__(input.y); _ = input.y`,
			},
			wantSupport: []string{
				`package partial

				__not1_3_2__(z1) if {
					sum([z1, 1]) > 3
				}`,
			},
		},
		{
			note:  "negation: inline disjunction",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { not q }
				q if { input.x = 1 }
				q if { input.x = 2 }
				`,
			},
			wantQueries: []string{
				`not input.x = 1; not input.x = 2`,
			},
			ignoreOrder: true,
		},
		{
			note:  "negation: inline disjunction with args",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { input.x = x; not q(x) }
				q(x) if { x = 1 }
				q(x) if { x = 2 }`,
			},
			wantQueries: []string{
				`not input.x = 1; not input.x = 2; _ = input.x`,
			},
			ignoreOrder: true,
		},
		{
			note:  "negation: inline double negation (for all or universal quantifier pattern)",
			query: `data.test.p = true`,
			modules: []string{`
				package test

				p if {
					x = input[i]
					not f(x)
				}

				f(x) if {
					q[y]
					not g(y, x)
				}

				g(1, x) if {
					x.a = "foo"
				}

				g(2, x) if {
					x.b < 7
				}

				q = {
					1, 2
				}
			`},
			wantQueries: []string{
				`input[i1].a = "foo"; data.partial.__not3_1_8__(input[i1])`,
			},
			wantSupport: []string{
				`package partial

				__not3_1_8__(__local0__3) if { __local0__3.b < 7 }`,
			},
		},
		{
			note:  "negation: inline cross product",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if {
					not q
				}

				q if {
					x = r[_]
					not f(x)
				}

				f({"key": "a", "values": values}) if {
					input.x = values[_]
				}

				f({"key": "b", "values": values}) if {
					input.y = values[_]
				}

				f({"key": "c", "values": values}) if {
					input.z = values[_]
				}

				r = [
					{"key": "a", "values": [1,2]},
					{"key": "b", "values": [3,4,5]},
					{"key": "c", "values": [6]},
				]`,
			},
			wantQueries: []string{
				`1 = input.x; 3 = input.y; 6 = input.z`,
				`1 = input.x; 4 = input.y; 6 = input.z`,
				`1 = input.x; 5 = input.y; 6 = input.z`,
				`2 = input.x; 3 = input.y; 6 = input.z`,
				`2 = input.x; 4 = input.y; 6 = input.z`,
				`2 = input.x; 5 = input.y; 6 = input.z`,
			},
		},
		{
			note:  "negation: inline cross product with live vars",
			query: "input.x = x; input.y = y; not data.test.p[[x,y]]",
			modules: []string{
				`package test

					p contains [0, 1]
					p contains [2, 3]`,
			},
			wantQueries: []string{
				`input.x = x; input.y = y; not x = 0; not x = 2`,
				`input.x = x; input.y = y; not x = 0; not y = 3`,
				`input.x = x; input.y = y; not y = 1; not x = 2`,
				`input.x = x; input.y = y; not y = 1; not y = 3`,
			},
		},
		{
			note:  "negation: cross product limit",
			query: "data.test.p = true",
			modules: []string{
				`package test
				p if {
					not q
				}
				q if {
					# size of cross product is 27 which exceeds default limit
					a = {1,2,3}
					a[x]
					input.x = x
					input.y = x
					input.z = 0
				}
				`,
			},
			wantQueries: []string{`not data.partial.__not1_0_2__`},
			wantSupport: []string{
				`package partial

				__not1_0_2__ if { input.x = 1; input.y = 1; input.z = 0 }
				__not1_0_2__ if { input.x = 2; input.y = 2; input.z = 0 }
				__not1_0_2__ if { input.x = 3; input.y = 3; input.z = 0 }
				`,
			},
		},
		{
			note:  "negation: inlining namespaced variables",
			query: "data.test.p[x]",
			modules: []string{
				`package test

				p contains y if {
					y = input
					not y = 1
				}
				`,
			},
			wantQueries: []string{
				`x = input; not x = 1; x`,
			},
		},
		{
			note:  "negation: inlining transitive unknown",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { input = z; [z] = x; not q[x] }

				q contains [1]
				q contains [2]`,
			},
			wantQueries: []string{
				`not input = 1; not input = 2`,
			},
		},

		{
			note:            "disable inlining: partial rule namespaced variables (negation)",
			query:           "data.test.p[x]",
			disableInlining: []string{"data.test.p"},
			modules: []string{
				`package test

				p contains y if {
					y = input
					not y = 1
				}
				`,
			},
			wantQueries: []string{
				`data.partial.test.p[x]`,
			},
			wantSupport: []string{
				`package partial.test

				p contains y1 if { y1 = input; not y1 = 1 }`,
			},
		},
		{
			note:            "disable inlining: complete rule namespaced variables (negation)",
			query:           "data.test.p = x",
			disableInlining: []string{"data.test.p"},
			modules: []string{
				`package test

				p = y if {
					y = input
					not y = 1
				}
				`,
			},
			wantQueries: []string{
				`data.partial.test.p = x`,
			},
			wantSupport: []string{
				`package partial.test

				p = y1 if { y1 = input; not y1 = 1 }`,
			},
		},

		{
			note:  "disable inlining: negation treats as unknown",
			query: "data.test.p = true",
			modules: []string{
				`package test

				p if { not q }

				q if { r }

				r = false`,
			},
			disableInlining: []string{"data.test.r"},
			wantQueries:     []string{"not data.partial.test.r"},
			wantSupport: []string{
				`package partial.test

				r = false`,
			},
		},

		{
			note:  "shallow inlining: iteration and negation",
			query: "data.test.p = true",
			modules: []string{
				`
					package test

					p if {
						r[x]
						not input[x]
					}

					r contains 1
					r contains 2
				`,
			},
			shallow:     true,
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{
				`
					package partial.test

					p if { not data.partial.__not1_1_4__ }
					p if { not data.partial.__not1_1_5__ }
				`,
				`
					package partial

					__not1_1_4__ if { input[1] = x_term_4_01; x_term_4_01 }
					__not1_1_5__ if { input[2] = x_term_5_01; x_term_5_01 }
				`,
			},
		},

		{
			note:        "negation: save inline negated with",
			query:       `not input with data.x as 2; data.x = 1`,
			data:        `{"x": 1}`,
			wantQueries: []string{"not input with data.x as 2"},
		},
		{
			note:  "negation: save negated expr using plugged with value",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					x = 1
					not q with input.x as x
				}

				q if {
					r[input.x]
				}

				r contains 1
				r contains 2
			`},
			disableInlining: []string{"data.test.q"},
			wantQueries:     []string{"not data.partial.test.q with input.x as 1"},
			wantSupport: []string{`
				package partial.test

				q if { 1 = input.x }
				q if { 2 = input.x }
			`},
		},
		{
			note:        "negation: save inline negated with (undefined)",
			query:       `not input with data.x as 1; data.x = 1`,
			wantQueries: []string{},
		},

		{
			note:  "copy propagation: apply to support rules",
			query: `data.test.p = true`,
			modules: []string{`
				package test

				p if {
					not q
				}

				q if {
					input.x = x
					x = y
					y = 1
				}
			`},
			wantQueries: []string{`not input.x = 1`},
		},
		{
			note:  "copy propagation: apply to support rules: head vars are live",
			query: `data.test.p = true`,
			modules: []string{`
				package test

				p if {
					input.x = z; not q[z]
				}

				q contains y if {
					x = 1
					x = a
					a = y
				}
			`},
			wantQueries: []string{`not input.x = 1; _ = input.x`},
		},
		{
			note:  "copy propagation: apply to support rules: head vars are live, enumeration",
			query: `data.test.p = true`,
			modules: []string{`
				package test

				p if {
					input.x = z; not q[z]
				}

				q contains y if {
					some x in [1, 2]
					x = a
					a = y
				}
			`},
			wantQueries: []string{`not input.x = 1; not input.x = 2; _ = input.x`},
		},
		{
			note:  "copy propagation: nested not body (double negation)",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not q
				}

				q if {
					input.items[i] = x
					not f(x)
				}

				f(x) if {
					a = x.value
					a > 10
				}
			`},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{
				`
					package partial
					
					__not1_0_2__ = true if {
						not data.partial.__not3_1_4__(x3)
						x3 = input.items[i3]
					}

					__not3_1_4__(x3) = true if {
						gt(x3.value, 10)
					}
				`,
			},
		},

		{
			note:  "default rule inlining, sole ref, not",
			query: "data.test.p",
			modules: []string{`package test
					p if {
						not q
					}
					
					default q := false
					
					q if { input.x = 7 }
				`},
			wantQueries: []string{"not input.x = 7"},
		},

		// Test cases for when the compiler expands a one-line negated expression into multiple expressions,
		// necessitating a not-body to close over all expanded expressions
		// NOTE: The can-inline-check for negated expressions doesn't allow nested refs, which now actually can be safely wrapped in a not-body.
		// We can relax this now, but it would require updating the type-checker to allow nested calls. But if we wait until the not-body
		// syntax ('not {...}') is allowed, that change will be unnecessary and we'd instead simply inline the negated composite expression inside the not-body.

		{
			note:        "not-body: negated expression expansion",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`
				package test
				
				p if {
					not input.x + 1 = 2
				}
			`},
			wantQueries: []string{"not data.partial.__not1_0_2__"},
			wantSupport: []string{`
				package partial
				__not1_0_2__ = true if { plus(input.x, 1, 2) }
			`},
		},
		{
			note:        "not-body: negated expression expansion, inlining",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`
				package test
				
				p if {
					not q + 1 = 2
				}
				
				q := x if {
					x := input.x
				} 
			`},
			wantQueries: []string{"not data.partial.__not1_0_2__"},
			wantSupport: []string{`
				package partial
				__not1_0_2__ = true if { plus(input.x, 1, 2) }
			`},
		},
		{
			note:        "not-body: negated expression expansion, inlining, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`
				package test
				
				p if {
					not q + 1 = 2
				}
				
				q := x if {
					x := input.x
				} 
			`},
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{`
				package partial.test
				
				p = true if { 
					not data.partial.__not1_0_2__
				}
				
				q = __local0__3 if { 
					__local0__3 = input.x 
				}
			`, `
				package partial

				__not1_0_2__ = true if { 
					data.partial.test.q = __local2__1
					plus(__local2__1, 1, __local1__1)
					__local1__1 = 2 
				}
			`},
		},
		{
			note:        "not-body: negated expression expansion: not body preserves outer var",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					x = input.x
					not q(x, input.y)
				}

				q(x, y) if {
					x = y
				}
			`},
			// x requires a presence check, y does not.
			wantQueries: []string{`not input.x = input.y; _ = input.x`},
		},

		{
			note:        "not-body: negated expression expansion, inlining, with on outer negation",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`
				package test
				
				p if {
					not q + 1 = 2 with input.x as 1
				}
				
				q := x if {
					x := input.x
				} 
			`},
			wantQueries: []string{"not data.partial.__not1_0_2__ with input.x as 1"},
			wantSupport: []string{`
				package partial.test
				
				q = __local0__3 if { 
					__local0__3 = input.x
				}
			`, `
				package partial
				
				__not1_0_2__ = true if { 
					plus(data.partial.test.q, 1, 2)
				}
			`},
		},
		{
			note:        "not-body: negated expression expansion, inlining, with inside negation",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`
				package test
				
				p if {
					not q + 1 = 2
				}
				
				q := x if {
					x := r with input.x as 1
				} 

				r := x if {
					x := input.x
				} 
			`},
			wantQueries: []string{"not data.partial.__not1_0_2__"},
			wantSupport: []string{`
				package partial.test
				
				r = __local1__4 if { 
					__local1__4 = input.x 
				}
			`, `
				package partial
				
				__not1_0_2__ = true if { 
					data.partial.test.r = __local3__1 with input.x as 1
					plus(__local3__1, 1, 2)
				}
			`},
		},
		{
			note:        "not-body: negated expression expansion, inlining, with (unknown value)",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`
				package test
				
				p if {
					not q + 1 = 2 with input.x as input.y
				}
				
				q := x if {
					x := input.x
				} 
			`},
			// Unknown 'with' values will save the expression instead of PE:ing it, which is why it remains as-is in the query instead of generating a support rule.
			// Note: the '_ = input.y' residual is redundant in this case, but is also only surfacing a transformation by the 'RewriteWithValues' compiler stage.
			wantQueries: []string{"not plus(data.test.q, 1, 2) with input.x as input.y; _ = input.y"},
		},

		{
			note:        "not-body: multi-expression, inline",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test
				import future.keywords.not
				p if {
					not {
						input.x = 1
						input.y = 2
					}
				}
			`},
			wantQueries: []string{"not {input.x = 1; input.y = 2}"},
			ignoreOrder: true,
		},
		{
			note:        "not-body: multi-expression, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`
				package test
				import future.keywords.not
				p if {
					not {
						input.x = 1
						input.y = 2
					}
				}
			`},
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{`
				package partial.test
				
				p = true if { not input.x = 1 }
				p = true if { not input.y = 2 }
			`},
			ignoreOrder: true,
		},

		{
			note:        "not-body: multi-expression, interdependent expressions, inline",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test
				import future.keywords.not
				p if {
					not {
						a = input.x
						b = input.y
						a == 1
						b == 2
						a == b
					}
				}
			`},
			wantQueries: []string{"not {a1 = input.x; b1 = input.y; a1 = 1; b1 = 2; a1 = b1}"},
			ignoreOrder: true,
		},
		{
			note:        "not-body: multi-expression, interdependent expressions, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`
				package test
				import future.keywords.not
				p if {
					not {
						a = input.x
						b = input.y
						a == 1
						b == 2
						a == b
					}
				}
			`},
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{`
				package partial
				
				__not1_0_2__ = true if { 
					a1 = input.x
					b1 = input.y
					a1 = 1
					b1 = 2
					a1 = b1
				}
			`, `package partial.test
				
				p = true if { 
					not data.partial.__not1_0_2__ 
				}
			`},
			ignoreOrder: true,
		},

		{
			note:        "not-body: multi-expression, compound expressions",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test

				p if {
					not {
						(input.x + 1) > 10
						input.y / input.z < 5
					}
				}
			`},
			// The compound expressions can't be inlined, so they need support rules
			wantQueries: []string{"not {gt(plus(input.x, 1), 10); lt(div(input.y, input.z), 5)}"},
		},
		{
			note:        "not-body: multi-expression, compound expressions, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`package test

				p if {
					not {
						(input.x + 1) > 10
						input.y / input.z < 5
					}
				}
			`},
			// The compound expressions can't be inlined, so they need support rules
			wantQueries: []string{"data.partial.test.p = true"},
			wantSupport: []string{`package partial.test
				
				p = true if { 
					not data.partial.__not1_0_2__ 
				}
			`, `package partial
				
				__not1_0_2__ = true if { 
					__local2__1 = input.x
					plus(__local2__1, 1, __local0__1)
					gt(__local0__1, 10)
					__local3__1 = input.y
					__local4__1 = input.z
					div(__local3__1, __local4__1, __local1__1)
					lt(__local1__1, 5) 
				}
			`},
			ignoreOrder: true,
		},

		{
			note:        "not-body: with modifier",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not {
						input.x = 1
					} with input.x as 2
				}
			`},
			wantQueries: []string{`not {input.x = 1} with input.x as 2`},
		},

		{
			note:        "not-body: outer variable binding",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
			
				p if {
					x = input.x
					not {
						x = 1
						x = input.y
					}
				}
			`},
			wantQueries: []string{"not {input.x = 1; input.x = input.y}; _ = input.x"},
			ignoreOrder: true,
		},

		{
			note:        "not-body: nested double negation",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test

				p if {
					not {
						input.items[_] = x
						not { x > 10 }
					}
				}
			`},
			wantQueries: []string{`not {not {gt(x1, 10)}; x1 = input.items[_]}`},
		},
		{
			note:        "not-body: nested double negation, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`package test

				p if {
					not {
						input.items[_] = x
						not { x > 10 }
					}
				}
			`},
			wantQueries: []string{`data.partial.test.p = true`},
			wantSupport: []string{`package partial
				
				__not1_0_2__ = true if { 
					input.items[_] = x1
					not gt(x1, 10)
				}
			`, `package partial.test
				
				p = true if { 
					not data.partial.__not1_0_2__
				}
			`},
			ignoreOrder: true,
		},

		{
			note:        "not-body: disjunctive rule call",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not {
						q
						input.y = 1
					}
				}
				
				q if { input.x = 1 }
				q if { input.x = 2 }
			`},
			wantQueries: []string{`not {input.x = 1; input.y = 1}; not {input.x = 2; input.y = 1}`},
			ignoreOrder: true,
		},
		{
			note:        "not-body: disjunctive rule call, shallow",
			notBodyOnly: true,
			shallow:     true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not {
						q
						input.y = 1
					}
				}
				
				q if { input.x = 1 }
				q if { input.x = 2 }
			`},
			wantQueries: []string{`data.partial.test.p = true`},
			wantSupport: []string{`package partial.test

				p = true if { 
					not data.partial.__not1_0_2__ 
				}
				
				q = true if { input.x = 1 }
				q = true if { input.x = 2 }
			`, `package partial
				
				__not1_0_2__ = true if { 
					data.partial.test.q = x_term_2_01
					x_term_2_01
					input.y = 1
				}
			`},
			ignoreOrder: true,
		},

		{
			note:        "not-body: complemented cartesian product, inlining disabled because of nested call/ref",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q # This implicit not-body triggers complemented cartesian product generation
				}
				
				q if {
					not {
						input.x = 1
						input.y = 2
					}
					input.a > 3 # ref (input.a) inside call (gt) nesting; inlining disabled
				}
			`},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{`package partial
				
				__not1_0_2__ = true if {
					not {
						input.x = 1
						input.y = 2
					}
					gt(input.a, 3)
				}
			`},
			ignoreOrder: true,
		},
		{
			note:        "not-body: complemented cartesian product, inlining disabled because of nested call/ref inside not-body",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q # This implicit not-body triggers complemented cartesian product generation
				}
				
				q if {
					not {
						input.x = 1
						input.y > 2 # ref (input.y) inside call (gt) nesting; inlining disabled
					}
					input.a = 3
				}
			`},
			wantQueries: []string{
				`not data.partial.__not1_0_2__`,
			},
			wantSupport: []string{`package partial
				
				__not1_0_2__ = true if {
					not {
						input.x = 1
						gt(input.y, 2)
					}
					input.a = 3
				}
			`},
			ignoreOrder: true,
		},
		{
			note:        "not-body: complemented cartesian product, multi-element complement",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q # This implicit not-body triggers complemented cartesian product generation
				}
				
				q if {
					not {
						input.x = 1
						input.y = 2
					}
					input.a = "foo"
				}
			`},
			wantQueries: []string{
				`input.x = 1; input.y = 2`,
				`not input.a = "foo"`,
			},
			ignoreOrder: true,
		},
		{
			note:        "not-body: complemented cartesian product, multi-element complement (2)",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q
				}
				
				q if {
					not {
						input.x = 1
						input.y = 2
						input.z = 3
					}
					input.a = 4
					input.b = 5
					not input.c = 6
				}
			`},
			wantQueries: []string{
				`input.x = 1; input.y = 2; input.z = 3`,
				`not input.a = 4`,
				`not input.b = 5`,
				`input.c = 6`,
			},
			ignoreOrder: true,
		},
		{
			note:        "not-body: complemented cartesian product, multi-element complement with disjunction",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q
				}
				
				q if {
					not {
						input.x = 1
						input.y = 2
					}
					input.a = "foo"
				}
				
				q if {
					input.z = 3
				}
			`},
			wantQueries: []string{
				`input.x = 1; input.y = 2; not input.z = 3`,
				`not input.a = "foo"; not input.z = 3`,
			},
			ignoreOrder: true,
		},

		{
			note:        "not-body and legacy negation mix",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not {
						input.x = 1
						input.y = 2
					}
				}
			`},
			// Legacy modules
			moduleASTs: []*ast.Module{
				ast.MustParseModule(`package test
					p if {
						not input.z = 3
					}
				`),
			},
			wantQueries: []string{
				`not {input.x = 1; input.y = 2}`,
			},
			// legacy queries
			wantQueryASTs: []ast.Body{
				ast.MustParseBody(`not input.z = 3`),
			},
		},
		{
			note:        "not-body and legacy negation mix, legacy calls not-body",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				q if {
					not {
						input.x = 1
						input.y = 2
					}
				}
			`},
			// Legacy modules
			moduleASTs: []*ast.Module{
				ast.MustParseModule(`package test
					p if {
						not q
					}
				`),
			},
			wantQueries: []string{
				`input.x = 1; input.y = 2`,
			},
		},
		{
			note:        "not-body and legacy negation mix, not-body calls legacy, explicit not-body",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not { q }
				}
			`},
			// Legacy modules
			moduleASTs: []*ast.Module{
				ast.MustParseModule(`package test
					q if {
						not input.x = 1
					}
				`),
			},
			// not {not input.x = 1}
			wantQueryASTs: []ast.Body{
				ast.NewBody(
					ast.NotExpr(

						&ast.Expr{ // legacy negation (equivalent to implicit not-body when serialized to Rego).
							Negated: true,
							Terms: []*ast.Term{
								{Value: ast.Equality.Ref()},
								ast.NewTerm(ast.InputRootRef.Append(ast.InternedTerm("x"))),
								ast.InternedTerm(1),
							},
						},
					),
				),
			},
		},
		{
			note:        "not-body and legacy negation mix, not-body calls legacy, implicit not-body",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not q 
				}
			`},
			// Legacy modules
			moduleASTs: []*ast.Module{
				ast.MustParseModule(`package test
					q if {
						not input.x = 1
					}
				`),
			},
			wantQueries: []string{`input.x = 1`},
		},
		{
			note:        "not-body and legacy negation mix, not-body calls legacy, multiple expressions in not-body",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`package test
				
				p if {
					not {
						input.x = 1
						q
					}
				}
			`},
			// Legacy modules
			moduleASTs: []*ast.Module{
				ast.MustParseModule(`package test
					q if {
						not input.y = 2
					}
				`),
			},
			// not {input.x = 1; not input.y = 2}
			wantQueryASTs: []ast.Body{
				ast.NewBody(
					ast.NotExpr(
						ast.Equality.Expr(
							ast.RefTerm(ast.InputRootDocument, ast.InternedTerm("x")),
							ast.InternedTerm(1),
						),
						&ast.Expr{ // legacy negation (equivalent to implicit not-body when serialized to Rego).
							Negated: true,
							Terms: []*ast.Term{
								{Value: ast.Equality.Ref()},
								ast.RefTerm(ast.InputRootDocument, ast.InternedTerm("y")),
								ast.InternedTerm(2),
							},
						},
					),
				),
			},
		},

		// Nesting inside every-body
		{
			note:        "every+negation: implicit body, concrete-bound outer var",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`package test
				p if {
					z = 42
					every y in input.xs {
						not f(z, y)
					}
				}
				f(_, _) := true`},
			wantQueries: []string{
				`every __local0__1, __local1__1 in input.xs { 
					not data.test.f(42, __local1__1)
				}`,
			},
		},
		{
			note:  "every+negation: implicit body, unknown-bound outer var",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					x = input.foo
					every y in [1, 2] {
						not f(x, y)
					}
				}
				f(_, _) := false`},
			wantQueries: []string{`x1 = input.foo`},
		},
		{
			note:        "every+negation: explicit body, concrete-bound outer var",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`package test
				p if {
					z = 42
					every y in input.xs {
						not { f(z, y) }
					}
				}
				f(_, _) := true`},
			wantQueries: []string{
				`every __local0__1, __local1__1 in input.xs { 
					not { data.test.f(42, __local1__1) } 
				}`,
			},
		},
		{
			note:        "every+negation: explicit body, unknown-bound outer var",
			notBodyOnly: true,
			query:       "data.test.p",
			modules: []string{`package test
				p if {
					x = input.foo
					every y in [1, 2] {
						not { f(x, y) }
					}
				}
				f(_, _) := false`},
			wantQueries: []string{`x1 = input.foo`},
		},
		{
			note:  "every+negation: implicit body, comparison expression",
			query: "data.test.p",
			modules: []string{`package test
				p if {
					v = input.threshold
					every y in [1, 2] {
						not v == y
					}
				}`},
			wantQueries: []string{`not input.threshold = 1; not input.threshold = 2; _ = input.threshold`},
		},

		// inner and/or, with unknowns

		{
			note:            "not (and): unknown inside",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					not { input.x > 0 and true }
				}`},
			wantQueries: []string{`not {gt(input.x, 0)}`},
		},
		{
			note:            "not (or): unknowns in both operands",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					not { input.x > 0 or input.y > 0 }
				}`},
			wantQueries: []string{`not {gt(input.x, 0) or gt(input.y, 0)}`},
		},
		{
			note:            "not (and): unknown lhs, rhs static false ",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					not { input.x > 0 and false }
				}`},
			wantQueries: []string{``},
		},
		{
			note:            "not (or): unknown rhs, lhs static true",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					not {true or input.y > 0}
				}`},
		},
		{
			note:            "and (not): unknown inside",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					{ x := input.x; not x > 0 } and true 
				}`},
			wantQueries: []string{`not gt(input.x, 0); _ = input.x`},
		},
		{
			note:            "or (not): unknown inside",
			logicalKeywords: true,
			notBodyOnly:     true,
			query:           "data.test.p = true",
			modules: []string{`package test
				p if {
					{ x := input.x; not x > 0 } or true 
				}`},
			wantQueries: []string{``},
		},
		// Copy propagation must not drop the definedness check of a variable that
		// is bound to an unknown ref and then only used under negation: the
		// negation alone is true if the ref is undefined, while the original
		// query is not.
		{
			note:  "negation: outer binding only used under negation keeps definedness check",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "guest"
				}
			`},
			wantQueries: []string{`not input.role = "guest"; _ = input.role`},
		},
		{
			note:  "negation: outer assignment only used under negation keeps definedness check",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role := input.role
					not role == "guest"
				}
			`},
			wantQueries: []string{`not input.role = "guest"; _ = input.role`},
		},
		{
			note:  "negation: outer binding only used under negation, reversed unification",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					input.role = role
					not role == "guest"
				}
			`},
			wantQueries: []string{`not input.role = "guest"; _ = input.role`},
		},
		{
			note:  "negation: outer binding only used under multiple negations",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "g"
					not role == "h"
				}
			`},
			wantQueries: []string{`not input.role = "g"; not input.role = "h"; _ = input.role`},
		},
		{
			note:  "negation: outer binding only used under negation via alias",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					y = role
					not y == "g"
				}
			`},
			wantQueries: []string{`not input.role = "g"; _ = input.role`},
		},
		{
			note:  "negation: call binding only used under negation is kept as a variable, evaluated once",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					z = lower(role)
					not z == "g"
				}
			`},
			wantQueries: []string{`not __local0__1 = "g"; __local0__1 = lower(input.role)`},
		},
		{
			note:  "negation: non-deterministic call binding only used under negation is evaluated once",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					t = time.now_ns()
					not t == input.x
				}
			`},
			wantQueries: []string{`not __local0__1 = input.x; __local0__1 = time.now_ns()`},
		},
		{
			note:  "negation: call binding used positively and under negation is evaluated once",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					z = lower(role)
					z != "a"
					not z == "g"
				}
			`},
			wantQueries: []string{`__local0__1 != "a"; not __local0__1 = "g"; __local0__1 = lower(input.role)`},
		},
		{
			note:  "negation: alias of a call binding used positively and under negation is evaluated once",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role := input.role
					z := lower(role)
					w := z
					z != "a"
					not w == "g"
				}
			`},
			wantQueries: []string{`__local3__1 != "a"; not __local3__1 = "g"; __local3__1 = lower(input.role)`},
		},
		{
			note:  "negation: call binding used in a comprehension under negation",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role := input.role
					z := lower(role)
					count([1 | not z == "g"]) == 1
				}
			`},
			wantQueries: []string{`__local4__1 = [1 | not lower(input.role) = "g"]; count(__local4__1, 1); __local2__1 = lower(input.role)`},
		},
		{
			note:  "negation: call binding used in an every body under negation",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role := input.role
					z := lower(role)
					every r in ["a", "b"] {
						not r == z
					}
				}
			`},
			wantQueries: []string{`not __local4__1 = "a"; not __local4__1 = "b"; __local4__1 = lower(input.role)`},
		},
		{
			note:  "negation: alias of a ref binding used in an every body under negation",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role := input.role
					y := role
					every r in ["a"] {
						not r == y
					}
				}
			`},
			wantQueries: []string{`not input.role = "a"; _ = input.role`},
		},
		{
			note:  "negation: outer binding under negation with a 'with' modifier keeps definedness check",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "g" with input.k as 1
				}
			`},
			wantQueries: []string{`not input.role = "g" with input.k as 1; _ = input.role`},
		},
		{
			note:  "known issue: negation: binding plugged into a with that mocks the bound ref",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "g" with input.role as "g"
				}
			`},
			// FIXME: residual semantics is different: copy-propagation brings in input.role which applies the 'with', where the original didn't
			wantQueries: []string{`not input.role = "g" with input.role as "g"; _ = input.role`},
		},
		{
			note:  "known issue: binding plugged into a with that mocks the bound ref",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					role == "g" with input.role as "x"
				}
			`},
			// FIXME: residual semantics is different: copy-propagation brings in input.role which applies the 'with', where the original didn't
			wantQueries: []string{`input.role = "g" with input.role as "x"`},
		},
		{
			note:          "known issue: negation: binding plugged into a with that mocks a ref also used in the expression",
			legacyNotOnly: true,
			query:         "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == input.role with input.role as "g"
				}
			`},
			// FIXME: residual semantics is different: copy-propagation brings in input.role which applies the 'with', where the original didn't
			wantQueries: []string{`not input.role = input.role with input.role as "g"; _ = input.role`},
		},
		{
			note:  "negation: explicit presence check is kept",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					input.x = _
					not input.x == 1
				}
			`},
			wantQueries: []string{`not input.x = 1; _ = input.x`},
		},
		{
			note:          "negation: function argument inlined into legacy negation keeps definedness check",
			legacyNotOnly: true,
			query:         "data.test.p = true",
			modules: []string{`
				package test

				p if not denied(input.user)

				denied(user) if user == "alice"
			`},
			// The '_ = input.user' residual is an artefact of the compiler hoisting 'input.user' to a local var
			wantQueries: []string{`not input.user = "alice"; _ = input.user`},
		},
		// Same policy as the legacy negation case above ..
		{
			note:        "not-body: argument evaluated inside the not body, no extra binding",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if { not denied(input.user) }

				denied(user) if user == "alice"
			`},
			// .. so copy-propagation is fully applied inside the not-body.
			wantQueries: []string{`not "alice" = input.user`},
		},
		{
			note:  "negation: argument of a function with a negation keeps definedness check",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if { negated(input.x) }

				negated(v) if { not v == "a" }
			`},
			// The arg to `negated` is effectively a presence check
			wantQueries: []string{`not input.x = "a"; _ = input.x`},
		},
		{
			note:        "not-body: argument of a function with an explicit not body keeps definedness check",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if { negated(input.x) }

				negated(v) if { not { v == "a" } }
			`},
			wantQueries: []string{`not { input.x = "a" }; _ = input.x`},
		},
		{
			note:        "not-body: argument of a function with a composite negation keeps definedness check",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if { negated(input.x) }

				negated(v) if { not startswith(lower(v), "a") }
			`},
			wantQueries: []string{`not data.partial.__not2_0_3__(input.x); _ = input.x`},
			wantSupport: []string{`
				package partial

				__not2_0_3__(__local0__2) = true if { startswith(lower(__local0__2), "a") }
			`},
		},
		{
			note:        "negation: two arguments of a function with a negation keep definedness checks",
			ignoreOrder: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if { negated(input.x, input.y) }

				negated(a, b) if { not a == b }
			`},
			wantQueries: []string{`not input.y = input.x; _ = input.y; _ = input.x`},
		},
		{
			note:  "negation: bare unknown ref under negation, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if { not input.x }
			`},
			wantQueries: []string{`not input.x`},
		},
		{
			note:  "negation: unification with a positive use, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					x = input.x
					x != 0
					not x == 1
				}
			`},
			wantQueries: []string{`input.x != 0; not input.x = 1`},
		},
		{
			note:  "negation: bare ref presence check, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					input.x
					not input.x == 1
				}
			`},
			wantQueries: []string{`input.x; not input.x = 1`},
		},
		{
			note:  "negation: bare var presence check, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					x = input.x
					x
					not x == 1
				}
			`},
			wantQueries: []string{`input.x; not input.x = 1`},
		},
		{
			note:        "not-body: nested negation of an outer binding keeps definedness check",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not { not role == "g" }
				}
			`},
			wantQueries: []string{`not { not input.role = "g" }; _ = input.role`},
		},
		{
			note:        "not-body: binding in an outer not body used under an inner negation",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not {
						x := input.x
						not x == 1
					}
				}
			`},
			wantQueries: []string{`not {not input.x = 1; _ = input.x}`},
		},
		{
			note:        "not-body: nested negation of a call binding",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					z := lower(input.role)
					not { not z == "g" }
				}
			`},
			wantQueries: []string{`not {not __local1__1 = "g"}; __local1__1 = lower(input.role)`},
		},
		{
			note:        "not-body: triple nested negation of an outer binding keeps definedness check",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not { not { not role == "g" } }
				}
			`},
			wantQueries: []string{`not {not {not input.role = "g"}}; _ = input.role`},
		},
		{
			note:        "not-body: outer binding used under a negation and under a nested negation",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "a"
					not { not role == "b" }
				}
			`},
			wantQueries: []string{`not input.role = "a"; not {not input.role = "b"}; _ = input.role`},
		},
		{
			note:  "negation: outer binding only used in a comprehension is kept",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					count([1 | not role == "g"]) == 1
				}
			`},
			wantQueries: []string{`__local1__1 = [1 | not input.role = "g"]; count(__local1__1, 1); role1 = input.role`},
		},
		{
			note:  "negation: outer binding used under negation and in following expression, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					not role == "g"
					role != "x"
				}
			`},
			wantQueries: []string{`not input.role = "g"; input.role != "x"`},
		},
		{
			note:  "negation: outer binding used in preceding expression and under negation, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					role != "x"
					not role == "g"
				}
			`},
			wantQueries: []string{`input.role != "x"; not input.role = "g"`},
		},
		{
			note:  "negation: unknown ref directly under negation, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not input.role == "g"
				}
			`},
			wantQueries: []string{`not input.role = "g"`},
		},
		{
			note:  "negation: constant binding used under negation, no extra binding",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					g = "g"
					not input.role == g
				}
			`},
			wantQueries: []string{`not input.role = "g"`},
		},
		{
			note:  "negation: outer binding under negation in every body keeps definedness check",
			query: "data.test.p = true",
			modules: []string{`
				package test

				p if {
					role = input.role
					every r in ["a", "b"] {
						not r == role
					}
				}
			`},
			wantQueries: []string{`not input.role = "a"; not input.role = "b"; _ = input.role`},
		},
		// Under the v2 'not' semantics, expressions inside the 'not' body are
		// part of the negation: an undefined value makes the body fail and the 'not'
		// succeed, in the query and in the residual. No bindings should be added.
		{
			note:        "not-body: inner binding does not add expressions",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not {
						x = input.x
						f(x)
					}
				}

				f(x) if { x > 0 }
			`},
			wantQueries: []string{`not { input.x > 0 }`},
		},
		{
			note:        "not-body: inner assignment does not add expressions",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not {
						x := input.x
						x == 1
					}
				}
			`},
			wantQueries: []string{`not { 1 = input.x }`},
		},
		{
			note:        "not-body: inner binding used by several expressions does not add expressions",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not {
						x := input.x
						f(x)
						x < 10
					}
				}

				f(x) if { x > 0 }
			`},
			wantQueries: []string{`not { input.x > 0; input.x < 10 }`},
		},
		{
			note:        "not-body: outer binding used in not body keeps definedness check, inner binding does not add expressions",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					y = input.y
					not {
						x = input.x
						x == y
					}
				}
			`},
			wantQueries: []string{`not { input.x = input.y }; _ = input.y`},
		},
		{
			note:        "not-body: composite negation expands into the not body, no extra binding",
			notBodyOnly: true,
			query:       "data.test.p = true",
			modules: []string{`
				package test

				p if {
					not startswith(lower(input.role), "g")
				}
			`},
			wantQueries: []string{`not data.partial.__not1_0_2__`},
			wantSupport: []string{`
				package partial

				__not1_0_2__ if { startswith(lower(input.role), "g") }
			`},
		},
	}

	ctx := t.Context()
	variants := map[string]ast.ParserOptions{
		"not": {},
		"not-body": func() ast.ParserOptions {
			return ast.ParserOptions{
				FutureKeywords: []string{"not"},
			}
		}(),
	}

	for n, popts := range variants {
		t.Run(n, func(t *testing.T) {
			for _, tc := range tests {

				if n == "not" && tc.notBodyOnly {
					continue
				}
				if n == "not-body" && tc.legacyNotOnly {
					continue
				}

				casePopts := popts
				if tc.logicalKeywords {
					casePopts.FutureKeywords = append(append([]string{}, popts.FutureKeywords...), "and", "or")
				}

				params := fixtureParams{
					note:          tc.note,
					query:         tc.query,
					modules:       tc.modules,
					moduleASTs:    tc.moduleASTs,
					data:          tc.data,
					input:         tc.input,
					parserOptions: casePopts,
				}

				prepareTest(ctx, t, params, func(ctx context.Context, t *testing.T, f fixture) {

					var save []string

					if tc.unknowns == nil {
						save = []string{"input"}
					} else {
						save = tc.unknowns
					}

					unknowns := make([]*ast.Term, len(save))
					for i, s := range save {
						unknowns[i] = ast.MustParseTerm(s)
					}

					disableInlining := make([]ast.Ref, len(tc.disableInlining))
					for i, s := range tc.disableInlining {
						disableInlining[i] = ast.MustParseRef(s)
					}

					var buf BufferTracer

					query := NewQuery(f.query).
						WithCompiler(f.compiler).
						WithStore(f.store).
						WithTransaction(f.txn).
						WithInput(f.input).
						WithTracer(&buf).
						WithUnknowns(unknowns).
						WithDisableInlining(disableInlining).
						WithSkipPartialNamespace(tc.skipPartialNamespace).
						WithShallowInlining(tc.shallow).
						WithNondeterministicBuiltins(tc.nondeterministicBuiltins)

					// Set genvarprefix so that tests can refer to vars in generated
					// expressions.
					query.genvarprefix = "x"

					partials, support, err := query.PartialRun(ctx)

					if err != nil {
						if buf != nil {
							PrettyTrace(os.Stdout, buf)
						}
						t.Fatal(err)
					}

					var expectedQueries []ast.Body

					if len(tc.wantQueryASTs) > 0 {
						expectedQueries = tc.wantQueryASTs
					}

					for i := range tc.wantQueries {
						expectedQueries = append(expectedQueries, ast.MustParseBodyWithOpts(tc.wantQueries[i], casePopts))
					}

					queriesA, queriesB := bodySet(partials), bodySet(expectedQueries)
					replaceWildcardsInBodySet(queriesA)
					replaceWildcardsInBodySet(queriesB)

					if !queriesB.Equal(queriesA, tc.ignoreOrder) {
						missing := queriesB.Diff(queriesA, tc.ignoreOrder)
						extra := queriesA.Diff(queriesB, tc.ignoreOrder)
						t.Errorf("Partial evaluation results differ. Expected %d queries but got %d queries:\nMissing:\n%v\nExtra:\n%v", len(queriesB), len(queriesA), missing, extra)
					}

					var expectedSupport []*ast.Module
					if len(tc.wantSupportASTs) > 0 {
						expectedSupport = tc.wantSupportASTs
					} else {
						for i := range tc.wantSupport {
							expectedSupport = append(expectedSupport, ast.MustParseModuleWithOpts(tc.wantSupport[i], casePopts))
						}
					}
					supportA, supportB := moduleSet(support), moduleSet(expectedSupport)
					replaceWildcardsInModuleSet(supportA)
					replaceWildcardsInModuleSet(supportB)

					if !supportA.Equal(supportB) {
						missing := supportB.Diff(supportA)
						extra := supportA.Diff(supportB)
						t.Errorf("Partial evaluation results differ. Expected %d modules but got %d:\nMissing:\n%v\nExtra:\n%v", len(supportB), len(supportA), missing, extra)
					}
				})
			}
		})
	}
}

// TestTopDownPartialEvalLogicalRoundTrip verifies semantic equivalence between
// the original and/or modules and their residuals.
func TestTopDownPartialEvalLogicalRoundTrip(t *testing.T) {
	t.Parallel()

	popts := ast.ParserOptions{
		FutureKeywords: []string{"and", "or", "not"},
	}

	cases := []struct {
		note   string
		module string
		inputs []string
	}{
		{
			note: "and: both unknowns",
			module: `package test
				p if {
					input.x > 0 and input.y > 0
				}`,
			inputs: []string{
				`{"x": 1, "y": 2}`,   // both true -> defined
				`{"x": -1, "y": 2}`,  // lhs false -> undefined
				`{"x": 1, "y": -2}`,  // rhs false -> undefined
				`{"x": -1, "y": -2}`, // both false -> undefined
			},
		},
		{
			note: "or: operand with a variable of its own, three queries",
			module: `package test
				p if {
					{ some g in input.groups; input.c == g } or input.a > 1
				}`,
			inputs: []string{`{"groups": ["x", "y"], "c": "y"}`, `{"groups": ["x"], "c": "y", "a": 2}`, `{"groups": [], "c": "y"}`},
		},
		{
			note: "or: not body with a builtin output, as an operand",
			module: `package test
				p if {
					input.a > 1 or not { count(input.groups) > 1 }
				}`,
			inputs: []string{`{"a": 2, "groups": [1, 2]}`, `{"a": 0, "groups": [1]}`, `{"a": 0, "groups": [1, 2]}`, `{}`},
		},
		{
			note: "and: with on an operand and on the and",
			module: `package test
				limit := 0
				p if {
					({ input.x > data.test.limit with data.test.limit as input.a } and true) with data.test.limit as 2
				}`,
			inputs: []string{`{"x": 3, "a": 5}`, `{"x": 3, "a": 1}`, `{"x": 1, "a": 0}`},
		},
		{
			note: "or: known true operand",
			module: `package test
				on := true
				p if {
					on or input.x > 0
				}`,
			inputs: []string{`{"x": 1}`, `{"x": -1}`, `{}`},
		},
		{
			note: "or: known undefined operand",
			module: `package test
				p if {
					data.test.nope or input.x > 0
				}`,
			inputs: []string{`{"x": 1}`, `{"x": -1}`, `{}`},
		},
		{
			note: "and: known true operand",
			module: `package test
				on := true
				p if {
					on and input.x > 0
				}`,
			inputs: []string{`{"x": 1}`, `{"x": -1}`, `{}`},
		},
		{
			note: "and: known undefined operand",
			module: `package test
				p if {
					input.x > 0 and data.test.nope
				}`,
			inputs: []string{`{"x": 1}`, `{"x": -1}`, `{}`},
		},
		{
			note: "or: both unknowns",
			module: `package test
				p if {
					input.x > 0 or input.y > 0
				}`,
			inputs: []string{
				`{"x": 1, "y": 2}`,   // both true -> defined (single result)
				`{"x": -1, "y": 2}`,  // lhs false -> defined via rhs
				`{"x": 1, "y": -2}`,  // rhs false -> defined via lhs
				`{"x": -1, "y": -2}`, // both false -> undefined
			},
		},
		{
			note: "and: explicit body operands",
			module: `package test
				p if {
					{ a := input.x; a > 0} and {b := input.y; b > 0 }
				}`,
			inputs: []string{
				`{"x": 1, "y": 2}`,
				`{"x": -1, "y": 2}`,
				`{"x": 1, "y": -2}`,
				`{"x": -1, "y": -2}`,
			},
		},
		{
			note: "or: explicit body operands",
			module: `package test
				p if {
					{ a := input.x; a > 0 } or { b := input.y; b > 0 }
				}`,
			inputs: []string{
				`{"x": 1, "y": 2}`,
				`{"x": -1, "y": 2}`,
				`{"x": 1, "y": -2}`,
				`{"x": -1, "y": -2}`,
			},
		},
		{
			note: "and: rhs comp, cross-scope vars",
			module: `package test
				p if {
					x := input.x
					true and {
						y := input.threshold
						s := {z | z := input.y[_]; z < x; z > y}
						count(s) > 0
					}
				}`,
			inputs: []string{
				`{"x": 10, "threshold": 2, "y": [3, 5, 7]}`, // s={3,5,7} -> defined
				`{"x": 0, "threshold": 5, "y": [3, 5, 7]}`,  // none < 0 -> undefined
				`{"x": 10, "threshold": 2, "y": [1, 2]}`,    // none > 2 -> undefined
			},
		},
		{
			note: "or: lhs comp, cross-scope vars",
			module: `package test
				p if {
					x := input.x
					{
						y := input.threshold
						s := {z | z := input.y[_]; z < x; z > y}
						count(s) > 0
					} or false
				}`,
			inputs: []string{
				`{"x": 10, "threshold": 2, "y": [3, 5, 7]}`,
				`{"x": 0, "threshold": 5, "y": [3, 5, 7]}`,
				`{"x": 10, "threshold": 2, "y": [1, 2]}`,
			},
		},
	}

	ctx := t.Context()

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			residualModule := residualModuleFor(t, ctx, tc.module, popts)

			for _, inp := range tc.inputs {
				t.Run("input="+inp, func(t *testing.T) {
					orig := pIsDefined(t, ctx, tc.module, "test", inp, popts)
					residual := pIsDefined(t, ctx, residualModule, "test_residual", inp, popts)
					if orig != residual {
						t.Errorf("round-trip mismatch for input %s: orig=%v residual=%v\nresidual module:\n%s",
							inp, orig, residual, residualModule)
					}
				})
			}
		})
	}
}

// TestTopDownPartialEvalNegationRoundTrip verifies that the residual of a policy
// where a variable bound to an unknown ref is used under negation is defined for
// the same inputs as the original policy. Inputs where the ref is undefined or
// false are the interesting ones.
func TestTopDownPartialEvalNegationRoundTrip(t *testing.T) {
	t.Parallel()

	roleInputs := []string{`{}`, `{"role": "guest"}`, `{"role": "admin"}`, `{"role": false}`, `{"other": 1}`}
	nestedInputs := []string{`{}`, `{"a": {}}`, `{"a": {"b": "g"}}`, `{"a": {"b": "x"}}`, `{"a": {"b": false}}`}
	xInputs := []string{`{}`, `{"x": "a"}`, `{"x": "b"}`, `{"x": false}`, `{"y": 1}`}
	userInputs := []string{`{}`, `{"user": "alice"}`, `{"user": "bob"}`, `{"user": false}`}
	xyInputs := []string{`{}`, `{"x": 1}`, `{"y": 1}`, `{"x": 1, "y": 1}`, `{"x": 1, "y": 2}`, `{"x": false, "y": false}`}

	cases := []struct {
		note        string
		module      string
		inputs      []string
		notBodyOnly bool
		legacyOnly  bool
	}{
		{
			note: "assignment, used under negation only",
			module: `package test
				p if {
					role := input.role
					not role == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "unification, used under negation only",
			module: `package test
				p if {
					role = input.role
					not role == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "reversed unification, used under negation only",
			module: `package test
				p if {
					input.role = role
					not role == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "alias, used under negation only",
			module: `package test
				p if {
					role := input.role
					y := role
					not y == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "used under multiple negations",
			module: `package test
				p if {
					role := input.role
					not role == "guest"
					not role == "admin"
				}`,
			inputs: roleInputs,
		},
		{
			note: "only used by a call, used under negation",
			module: `package test
				p if {
					role := input.role
					z := lower(role)
					not z == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "call used positively and under negation",
			module: `package test
				p if {
					role := input.role
					z := lower(role)
					z != "admin"
					not z == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "alias of a call binding used positively and under negation",
			module: `package test
				p if {
					role := input.role
					z := lower(role)
					w := z
					z != "admin"
					not w == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "call binding used in a comprehension under negation",
			module: `package test
				p if {
					role := input.role
					z := lower(role)
					count([1 | not z == "guest"]) == 1
				}`,
			inputs: roleInputs,
		},
		{
			note: "call binding used in an every body under negation",
			module: `package test
				p if {
					role := input.role
					z := lower(role)
					every r in ["a", "b"] {
						not r == z
					}
				}`,
			inputs: roleInputs,
		},
		{
			note: "alias of a ref binding used in an every body under negation",
			module: `package test
				p if {
					role := input.role
					y := role
					every r in ["a"] {
						not r == y
					}
				}`,
			inputs: roleInputs,
		},
		{
			note: "bare, used under negation",
			module: `package test
				p if {
					role := input.role
					not role
				}`,
			inputs: roleInputs,
		},
		{
			note: "chained refs, used under negation only",
			module: `package test
				p if {
					a := input.a
					y := a.b
					not y == "g"
				}`,
			inputs: nestedInputs,
		},
		{
			note: "ref with var head, used under negation only",
			module: `package test
				p if {
					a := input.a
					not a.b == "g"
				}`,
			inputs: nestedInputs,
		},
		{
			note: "in every body",
			module: `package test
				p if {
					role := input.role
					every r in ["guest", "admin"] {
						not r == role
					}
				}`,
			inputs: roleInputs,
		},
		{
			note: "also used positively afterwards",
			module: `package test
				p if {
					role := input.role
					not role == "guest"
					role != "admin"
				}`,
			inputs: roleInputs,
		},
		{
			note: "also used positively before",
			module: `package test
				p if {
					role := input.role
					role != "admin"
					not role == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "constant, used under negation",
			module: `package test
				p if {
					g := "guest"
					not input.role == g
				}`,
			inputs: roleInputs,
		},
		{
			note: "unknown ref directly under negation",
			module: `package test
				p if {
					not input.role == "guest"
				}`,
			inputs: roleInputs,
		},
		{
			note: "outer binding used in not body",
			module: `package test
				p if {
					role := input.role
					not { lower(role) == "guest" }
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "inner binding in not body",
			module: `package test
				p if {
					not {
						role := input.role
						role == "guest"
					}
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "inner binding in not body with call",
			module: `package test
				p if {
					not {
						role := input.role
						lower(role) == "guest"
					}
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "explicit presence check",
			module: `package test
				p if {
					input.x = _
					not input.x == "a"
				}`,
			inputs: xInputs,
		},
		{
			note: "with modifier",
			module: `package test
				p if {
					role := input.role
					not role == "guest" with input.k as 1
				}`,
			inputs: roleInputs,
		},
		{
			note: "comprehension",
			module: `package test
				p if {
					role := input.role
					count([1 | not role == "guest"]) == 1
				}`,
			inputs: roleInputs,
		},
		{
			note: "bare unknown ref under negation",
			module: `package test
				p if { not input.x }`,
			inputs: xInputs,
		},
		{
			note: "bare ref presence check, then negation",
			module: `package test
				p if {
					input.x
					not input.x == "a"
				}`,
			inputs: xInputs,
		},
		{
			note: "function argument inlined into legacy negation",
			module: `package test
				p if { not denied(input.user) }

				denied(user) if user == "alice"`,
			inputs:     userInputs,
			legacyOnly: true,
		},
		{
			note: "function argument inlined into v2 negation",
			module: `package test
				p if { not denied(input.user) }

				denied(user) if user == "alice"`,
			inputs:      userInputs,
			notBodyOnly: true,
		},
		{
			note: "argument of a function with a negation",
			module: `package test
				p if { negated(input.x) }

				negated(v) if { not v == "a" }`,
			inputs: xInputs,
		},
		{
			note: "argument of a function with an explicit not body",
			module: `package test
				p if { negated(input.x) }

				negated(v) if { not { v == "a" } }`,
			inputs:      xInputs,
			notBodyOnly: true,
		},
		{
			note: "two arguments of a function with a negation",
			module: `package test
				p if { negated(input.x, input.y) }

				negated(a, b) if { not a == b }`,
			inputs: xyInputs,
		},
		{
			note: "nested negation of an outer binding",
			module: `package test
				p if {
					role := input.role
					not { not role == "guest" }
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "binding in an outer not body used under an inner negation",
			module: `package test
				p if {
					not {
						x := input.x
						not x == 1
					}
				}`,
			inputs:      xInputs,
			notBodyOnly: true,
		},
		{
			note: "nested negation of a call binding",
			module: `package test
				p if {
					z := lower(input.role)
					not { not z == "guest" }
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "triple nested negation of an outer binding",
			module: `package test
				p if {
					role := input.role
					not { not { not role == "guest" } }
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
		{
			note: "outer binding used under a negation and under a nested negation",
			module: `package test
				p if {
					role := input.role
					not role == "guest"
					not { not role == "admin" }
				}`,
			inputs:      roleInputs,
			notBodyOnly: true,
		},
	}

	variants := map[string]ast.ParserOptions{
		"not":      {},
		"not-body": {FutureKeywords: []string{"not"}},
	}

	ctx := t.Context()

	for name, popts := range variants {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				if name == "not" && tc.notBodyOnly {
					continue
				}
				if name == "not-body" && tc.legacyOnly {
					continue
				}

				t.Run(tc.note, func(t *testing.T) {
					t.Parallel()

					residualModule := residualModuleFor(t, ctx, tc.module, popts)

					for _, inp := range tc.inputs {
						t.Run("input="+inp, func(t *testing.T) {
							orig := pIsDefined(t, ctx, tc.module, "test", inp, popts)
							residual := pIsDefined(t, ctx, residualModule, "test_residual", inp, popts)
							if orig != residual {
								t.Errorf("round-trip mismatch for input %s: orig=%v residual=%v\nresidual module:\n%s",
									inp, orig, residual, residualModule)
							}
						})
					}
				})
			}
		})
	}
}

func residualModuleFor(t *testing.T, ctx context.Context, module string, popts ast.ParserOptions) string {
	t.Helper()

	compiler, err := ast.CompileModulesWithOpt(
		map[string]string{"test.rego": module},
		ast.CompileOpts{ParserOptions: popts})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	queryBody, err := compiler.QueryCompiler().Compile(
		ast.MustParseBodyWithOpts("data.test.p = true", popts))
	if err != nil {
		t.Fatalf("compile query: %v", err)
	}

	store := inmem.New()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	partials, _, err := NewQuery(queryBody).
		WithCompiler(compiler).
		WithStore(store).
		WithTransaction(txn).
		WithUnknowns([]*ast.Term{ast.MustParseTerm("input")}).
		PartialRun(ctx)
	if err != nil {
		t.Fatalf("PartialRun: %v", err)
	}

	var sb strings.Builder
	sb.WriteString("package test_residual\n\n")
	for _, body := range partials {
		sb.WriteString("p if {\n")
		for _, expr := range body {
			sb.WriteByte('\t')
			sb.WriteString(expr.String())
			sb.WriteByte('\n')
		}
		sb.WriteString("}\n")
	}
	return sb.String()
}

func pIsDefined(t *testing.T, ctx context.Context, module, pkg, inputJSON string, popts ast.ParserOptions) bool {
	t.Helper()

	// An empty residual module (no `p` rule) means PE proved p is unconditionally
	// undefined; short-circuit to false without going through the compiler
	if pkg == "test_residual" && !strings.Contains(module, "p if") {
		return false
	}

	compiler, err := ast.CompileModulesWithOpt(
		map[string]string{pkg + ".rego": module},
		ast.CompileOpts{ParserOptions: popts})
	if err != nil {
		t.Fatalf("compile %s: %v\nmodule:\n%s", pkg, err, module)
	}

	queryBody, err := compiler.QueryCompiler().Compile(
		ast.MustParseBodyWithOpts("data."+pkg+".p", popts))
	if err != nil {
		t.Fatalf("compile query: %v", err)
	}

	store := inmem.New()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	rs, err := NewQuery(queryBody).
		WithCompiler(compiler).
		WithStore(store).
		WithTransaction(txn).
		WithInput(ast.MustParseTerm(inputJSON)).
		Run(ctx)
	if err != nil {
		t.Fatalf("query Run: %v", err)
	}
	return len(rs) > 0
}

// Transformed on copies, as ast.Transform rewrites refs in place.

func replaceWildcardsInBodySet(s bodySet) {
	for i := range s {
		x, _ := ast.TransformVars(s[i].Copy(), func(v ast.Var) (ast.Value, error) {
			if v.IsWildcard() {
				return ast.WildcardValue, nil
			}
			return v, nil
		})
		s[i] = x.(ast.Body)
	}
}

func replaceWildcardsInModuleSet(s moduleSet) {
	for i := range s {
		x, _ := ast.TransformVars(s[i].Copy(), func(v ast.Var) (ast.Value, error) {
			if v.IsWildcard() {
				return ast.WildcardValue, nil
			}
			return v, nil
		})
		s[i] = x.(*ast.Module)
	}
}

type fixtureParams struct {
	note          string
	data          string
	modules       []string
	moduleASTs    []*ast.Module
	query         string
	input         string
	parserOptions ast.ParserOptions
	compile       func(*testing.T, map[string]*ast.Module, ast.ParserOptions) *ast.Compiler
}

type fixture struct {
	query    ast.Body
	compiler *ast.Compiler
	store    storage.Store
	txn      storage.Transaction
	input    *ast.Term
}

func prepareTest(ctx context.Context, t *testing.T, params fixtureParams, f func(context.Context, *testing.T, fixture)) {

	t.Run(params.note, func(t *testing.T) {

		var store storage.Store

		if len(params.data) > 0 {
			j := util.MustUnmarshalJSON([]byte(params.data))
			store = inmem.NewFromObject(j.(map[string]any))
		} else {
			store = inmem.New()
		}

		err := storage.Txn(ctx, store, storage.TransactionParams{}, func(txn storage.Transaction) error {

			compiler := ast.NewCompiler()
			modules := map[string]*ast.Module{}
			opts := params.parserOptions

			if len(params.moduleASTs) > 0 {
				for i, module := range params.moduleASTs {
					modules[strconv.Itoa(i)] = module
				}
			}
			for i, module := range params.modules {
				j := len(params.moduleASTs) + i
				modules[strconv.Itoa(j)] = ast.MustParseModuleWithOpts(module, opts)
			}

			if params.compile != nil {
				compiler = params.compile(t, modules, opts)
			} else if compiler.Compile(modules); compiler.Failed() {
				t.Fatal(compiler.Errors)
			}

			var input *ast.Term
			if len(params.input) > 0 {
				input = ast.MustParseTerm(params.input)
			}

			queryContext := ast.NewQueryContext()

			queryCompiler := compiler.QueryCompiler().WithContext(queryContext)

			compiledQuery, err := queryCompiler.Compile(ast.MustParseBodyWithOpts(params.query, opts))
			if err != nil {
				t.Fatal(err)
			}

			f(ctx, t, fixture{
				query:    compiledQuery,
				compiler: compiler,
				store:    store,
				txn:      txn,
				input:    input,
			})

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

type bodySet []ast.Body

func (s bodySet) String() string {
	buf := make([]string, len(s))
	for i := range s {
		buf[i] = fmt.Sprintf("body %d: %v", i+1, s[i].String())
	}
	return strings.Join(buf, "\n")
}

func (s bodySet) Contains(b ast.Body, ignoreOrder bool) bool {
	for i := range s {
		if ignoreOrder {
			if bodyEqualUnordered(b, s[i]) {
				return true
			}
		} else {
			if s[i].Equal(b) {
				return true
			}
		}
	}
	return false
}

func (s bodySet) Diff(other bodySet, ignoreOrder bool) (r bodySet) {
	for i := range s {
		if !other.Contains(s[i], ignoreOrder) {
			r = append(r, s[i])
		}
	}
	return r
}

func (s bodySet) Equal(other bodySet, ignoreOrder bool) bool {
	return len(s.Diff(other, ignoreOrder)) == 0 && len(other.Diff(s, ignoreOrder)) == 0
}

func bodyEqualUnordered(a, b ast.Body) bool {
	for i := range a {
		found := false
		for j := range b {
			cpy := b[j].Copy()
			cpy.Index = a[i].Index // overwrite index to ensure comparison is unordered.
			if a[i].Compare(cpy) == 0 {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

type moduleSet []*ast.Module

func (s moduleSet) String() string {
	buf := make([]string, len(s))
	for i := range s {
		buf[i] = fmt.Sprintf("module %d: %v", i+1, s[i].String())
	}
	return strings.Join(buf, "\n")
}

func (s moduleSet) Contains(b *ast.Module) bool {
	for i := range s {
		if s[i].Package.Equal(b.Package) {
			rs1 := ast.NewRuleSet(s[i].Rules...)
			rs2 := ast.NewRuleSet(b.Rules...)
			if rs1.Equal(rs2) {
				return true
			}
		}
	}
	return false
}

func (s moduleSet) Diff(other moduleSet) (r moduleSet) {
	for i := range s {
		if !other.Contains(s[i]) {
			r = append(r, s[i])
		}
	}
	return r
}

func (s moduleSet) Equal(other moduleSet) bool {
	return len(s.Diff(other)) == 0 && len(other.Diff(s)) == 0
}

// testserver is started on first use rather than at init: as a package-level
// variable it bound a port for every run of this package's tests and
// benchmarks, one test being the only thing that asks for it.
var testserver = sync.OnceValue(func() *httptest.Server {
	return srv(func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"p": "x",
		})
	})
})

func srv(f func(http.ResponseWriter, *http.Request) error) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := f(w, r); err != nil {
			w.WriteHeader(500)
			fmt.Fprintln(w, err.Error())
		}
	}))
}

func TestTopDownPartialEvalBareTermDefaultFalseWithoutTracer(t *testing.T) {
	t.Parallel()

	c := ast.MustCompileModules(map[string]string{
		"test.rego": `package test
			default p := false
			p if q
			default q := false
			q if input == 7
		`,
	})

	// No tracer is set: the table driven tests always set one, and the
	// traced and untraced evaluation paths must agree.
	queries, support, err := NewQuery(ast.MustParseBody("data.test.p")).
		WithCompiler(c).
		WithUnknowns([]*ast.Term{ast.MustParseTerm("input")}).
		PartialRun(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(support) != 0 {
		t.Fatalf("expected no support rules, got: %v", support)
	}

	if len(queries) != 1 || !queries[0].Equal(ast.MustParseBody("input = 7")) {
		t.Fatalf("expected single query `input = 7`, got: %v", queries)
	}
}
