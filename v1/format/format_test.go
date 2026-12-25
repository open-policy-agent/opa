// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package format

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/ast/location"
)

func TestFormatNilLocation(t *testing.T) {
	tests := []struct {
		note        string
		regoVersion ast.RegoVersion
		rule        string
		module      string // parsed without locations, instead of rule
		exp         string
	}{
		{
			note:        "v0",
			regoVersion: ast.RegoV0,
			rule:        `r = y { y = "foo" }`,
			exp: `r = y {
	y = "foo"
}`,
		},
		{
			note:        "v1",
			regoVersion: ast.RegoV1,
			rule:        `r = y if { y = "foo" }`,
			exp: `r := y if y = "foo"
`,
		},
		{
			// Without locations, comments have no place to go.
			note:        "module without locations",
			regoVersion: ast.RegoV1,
			module:      "package test\n\n# METADATA\n# title: p\np := rego.metadata.rule()\n\nq := 1 # q\n",
			exp:         "package test\n\np := rego.metadata.rule()\n\nq := 1\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			var x any
			if tc.module != "" {
				x = ast.MustParseModuleWithOpts(tc.module, ast.ParserOptions{RegoVersion: tc.regoVersion, DropLocations: true})
			} else {
				rule := ast.MustParseRuleWithOpts(tc.rule, ast.ParserOptions{RegoVersion: tc.regoVersion})
				rule.Head.Location = nil
				x = rule
			}

			bs, err := AstWithOpts(x, Opts{RegoVersion: tc.regoVersion})
			if err != nil {
				t.Fatal(err)
			}

			if string(bs) != tc.exp {
				t.Fatalf("Expected:\n\n%q\n\nbut got:\n\n%q", tc.exp, string(bs))
			}
		})
	}
}

func TestFormatNilLocationEmptyBody(t *testing.T) {
	b := ast.NewBody()
	x, err := Ast(b)
	if len(x) != 0 || err != nil {
		t.Fatalf("Expected empty result but got: %q, err: %v", string(x), err)
	}
}

func TestFormatNilLocationFunctionArgs(t *testing.T) {
	b := ast.NewBody()
	s := ast.StringTerm(" ")
	s.SetLocation(location.NewLocation([]byte("\" \""), "p.rego", 2, 2))
	b.Append(ast.Split.Expr(ast.NewTerm(ast.Var("__local1__")), s, ast.NewTerm(ast.Var("__local2__"))))
	exp := "split(__local1__, \" \", __local2__)\n"
	bs, err := Ast(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(bs) != exp {
		t.Fatalf("Expected %q but got %q", exp, string(bs))
	}
}

func TestFormatSourceError(t *testing.T) {
	rego := "testfiles/v0/test.rego.error"
	contents, err := os.ReadFile(rego)
	if err != nil {
		t.Fatalf("Failed to read rego source: %v", err)
	}

	_, err = Source(rego, contents)
	if err == nil {
		t.Fatal("Expected parsing error, not nil")
	}

	exp := "1 error occurred: testfiles/v0/test.rego.error:27: rego_parse_error: unexpected eof token"

	if !strings.HasPrefix(err.Error(), exp) {
		t.Fatalf("Expected error message '%s', got '%s'", exp, err.Error())
	}
}

func TestFormatPreservesNestedComparisonGrouping(t *testing.T) {
	type groupingCase struct {
		name    string
		policy  string
		want    string
		comment string
	}
	cases := []groupingCase{
		{name: "both comparison operands", policy: `out := (input.a == 1) == (input.b == 2)`},
		{name: "left comparison", policy: `out := (input.a == 1) == true`},
		{name: "right comparison", policy: `out := true == (input.a == 1)`},
		{name: "mixed comparisons", policy: `out := (input.a != 1) == (input.b < 2)`},
		{name: "remaining comparisons", policy: `out := (input.a <= 1) != (input.b >= 2)`},
		{name: "three levels", policy: `out := ((input.a == 1) == true) != false`},
		{name: "left membership", policy: `out := (input.a in {"x"}) == false`},
		{name: "right membership", policy: `out := false == (input.a in {"x"})`},
		{name: "comparison inside membership", policy: `out := (input.a == "x") in {true}`},
		{name: "ordinary comparison", policy: `out := input.a == "x"`, want: `out := input.a == "x"`},
		{name: "standalone membership", policy: `out := input.a in {"x"}`, want: `out := input.a in {"x"}`},
		{name: "unification with comparison", policy: `allow if { out = input.a == 1 }`, want: `out = input.a == 1`},
		{name: "unification with membership", policy: `allow if { out = input.a in {1} }`, want: `out = input.a in {1}`},
		{name: "unification with parenthesized comparison", policy: `allow if { out = (input.a == 1) }`, want: `out = input.a == 1`},
		{name: "assignment with membership", policy: `out := input.a in {1}`, want: `out := input.a in {1}`},
		// These two cases reproduce the changed body and head from issue #9407.
		{name: "reported body", policy: `r := {"verdict": "vetoed"}
entry := ["POST"]
body if {
	(r.verdict == "permitted") == (entry[0] == "GET")
}`},
		{name: "reported head", policy: `profile := "bb-block"
head := (profile in {"default", "bb-public"}) == false`},
		{name: "nested membership", policy: `out := 1 in ({1, 2} == {1, 2})`},
		{name: "commented operand", policy: `out := (1 == # keep this comment
	1) == true`, comment: "# keep this comment"},
	}
	for _, op := range []string{"==", "!=", "<", "<=", ">", ">="} {
		nested := "input.a " + op + " 1"
		cases = append(cases,
			groupingCase{name: op + " nested left", policy: "out := (" + nested + ") == true"},
			groupingCase{name: op + " nested right", policy: "out := true == (" + nested + ")"},
		)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte("package p\n\n" + tc.policy + "\n")
			parserOpts := ast.ParserOptions{RegoVersion: ast.RegoV1}
			formatOpts := Opts{RegoVersion: ast.RegoV1}
			original, err := ast.ParseModuleWithOpts("p.rego", string(source), parserOpts)
			if err != nil {
				t.Fatal(err)
			}
			formatted, err := SourceWithOpts("p.rego", source, formatOpts)
			if err != nil {
				t.Fatal(err)
			}
			reparsed, err := ast.ParseModuleWithOpts("p.rego", string(formatted), parserOpts)
			if err != nil {
				t.Fatalf("formatted policy does not parse: %v\n%s", err, formatted)
			}
			if !original.Equal(reparsed) {
				t.Fatalf("formatting changed the AST:\nsource:\n%s\nformatted:\n%s", source, formatted)
			}
			if tc.want != "" && !strings.Contains(string(formatted), tc.want) {
				t.Fatalf("expected %q in formatted policy:\n%s", tc.want, formatted)
			}
			if tc.comment != "" && strings.Count(string(formatted), tc.comment) != 1 {
				t.Fatalf("expected comment exactly once in formatted policy:\n%s", formatted)
			}
			again, err := SourceWithOpts("p.rego", formatted, formatOpts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(formatted, again) {
				t.Fatalf("formatting is not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, again)
			}
		})
	}
}

func TestFormatPreservesNestedArithmeticGrouping(t *testing.T) {
	cases := []struct {
		name    string
		policy  string
		want    string
		comment string
		// sameAs is the policy the formatted output must parse to, when formatting
		// rewrites the call form (e.g. mul(a, b, x) to x = a * b).
		sameAs string
	}{
		{name: "template negation", policy: `a := 3
p := $"{2 * -a}"`, want: `$"{2 * (0 - a)}"`},
		{name: "template left group", policy: `p := $"{(1 + 2) * 3}"`, want: `$"{(1 + 2) * 3}"`},
		{name: "template right group", policy: `p := $"{1 - (2 - 3)}"`, want: `$"{1 - (2 - 3)}"`},
		{name: "template division", policy: `p := $"{input.a / (input.b - 4)}"`, want: `$"{input.a / (input.b - 4)}"`},
		{name: "template modulo", policy: `p := $"{(input.a + 1) % 2}"`, want: `$"{(input.a + 1) % 2}"`},
		{name: "template set operators", policy: `p := $"{({1} | {2}) & {2}}"`, want: `$"{({1} | {2}) & {2}}"`},
		{name: "template precedence made explicit", policy: `p := $"{1 + 2 * 3}"`, want: `$"{1 + (2 * 3)}"`},
		{name: "multi-line template", policy: "p := $`{(1 + 2) * 3}`", want: "$`{(1 + 2) * 3}`"},
		{name: "template comparison of arithmetic", policy: `p := $"{(1 + 2) * 3 == 9}"`, want: `$"{(1 + 2) * 3 == 9}"`},
		{name: "template plain operands", policy: `p := $"{input.a * input.b}"`, want: `$"{input.a * input.b}"`},
		{name: "body expression", policy: `p if {
	(1 + 2) * 3
}`, want: "(1 + 2) * 3"},
		{name: "assigned call result", policy: `p := x if {
	mul(plus(1, 2), 3, x)
}`, want: "x = (1 + 2) * 3", sameAs: `p := x if {
	x = (1 + 2) * 3
}`},
		{name: "commented operand", policy: `p := $"{(1 + # keep this comment
	2) * 3}"`, comment: "# keep this comment"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte("package p\n\n" + tc.policy + "\n")
			parserOpts := ast.ParserOptions{RegoVersion: ast.RegoV1}
			formatOpts := Opts{RegoVersion: ast.RegoV1}
			original, err := ast.ParseModuleWithOpts("p.rego", string(source), parserOpts)
			if err != nil {
				t.Fatal(err)
			}
			formatted, err := SourceWithOpts("p.rego", source, formatOpts)
			if err != nil {
				t.Fatal(err)
			}
			reparsed, err := ast.ParseModuleWithOpts("p.rego", string(formatted), parserOpts)
			if err != nil {
				t.Fatalf("formatted policy does not parse: %v\n%s", err, formatted)
			}
			if tc.sameAs != "" {
				original, err = ast.ParseModuleWithOpts("p.rego", "package p\n\n"+tc.sameAs+"\n", parserOpts)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !original.Equal(reparsed) {
				t.Fatalf("formatting changed the AST:\nsource:\n%s\nformatted:\n%s", source, formatted)
			}
			if tc.want != "" && !strings.Contains(string(formatted), tc.want) {
				t.Fatalf("expected %q in formatted policy:\n%s", tc.want, formatted)
			}
			if tc.comment != "" && strings.Count(string(formatted), tc.comment) != 1 {
				t.Fatalf("expected comment exactly once in formatted policy:\n%s", formatted)
			}
			again, err := SourceWithOpts("p.rego", formatted, formatOpts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(formatted, again) {
				t.Fatalf("formatting is not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, again)
			}
		})
	}
}

func TestFormatAssignedResultWithNestedComparisons(t *testing.T) {
	left := ast.Equal.Call(ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("a")), ast.IntNumberTerm(1))
	right := ast.Equal.Call(ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("b")), ast.IntNumberTerm(2))
	expr := ast.Equal.Expr(left, right, ast.VarTerm("out"))

	formatted, err := AstWithOpts(expr, Opts{RegoVersion: ast.RegoV1})
	if err != nil {
		t.Fatal(err)
	}
	const want = "out = (input.a == 1) == (input.b == 2)"
	if string(formatted) != want {
		t.Fatalf("expected %q, got %q", want, formatted)
	}
}

func TestFormatControlCharactersInGeneratedStrings(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "ref key",
			input: "package p\n\nr := input[\"k\\u0007k\"]\n",
			want:  "package p\n\nr := input[\"k\\u0007k\"]\n",
		},
		{
			name:  "rule head ref key",
			input: "package p\n\nA[\"a\\u0002b\"] := 1\n",
			want:  "package p\n\nA[\"a\\u0002b\"] := 1\n",
		},
		{
			name:  "template string part",
			input: "package p\n\nt := $\"a\\u0007b{input.x}\\u000b\"\n",
			want:  "package p\n\nt := $\"a\\u0007b{input.x}\\u000b\"\n",
		},
		{
			name:  "non-printable rune outside the BMP",
			input: "package p\n\nr := input[\"\\udb40\\udc01\"]\n",
			want:  "package p\n\nr := input[\"\\udb40\\udc01\"]\n",
		},
		{
			name:  "invisible format characters",
			input: "package p\n\nr := input[\"\\ufeffa\\u200bb\\u202ec\"]\n",
			want:  "package p\n\nr := input[\"\\ufeffa\\u200bb\\u202ec\"]\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SourceWithOpts("p.rego", []byte(tc.input), Opts{RegoVersion: ast.RegoV1})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("expected:\n%s\ngot:\n%s", tc.want, got)
			}
		})
	}
}

// A Rego string can't hold bytes that are not valid UTF-8, so formatting a
// string that has them must fail rather than write something that parses to a
// different value.
func TestFormatAstInvalidUTF8(t *testing.T) {
	invalid := ast.StringTerm("a\xffb")
	rule := func(value *ast.Term) *ast.Rule {
		return &ast.Rule{Head: ast.NewHead(ast.Var("r"), nil, value), Body: ast.NewBody(ast.NewExpr(ast.BooleanTerm(true)))}
	}

	cases := []struct {
		name string
		node any
	}{
		{name: "string", node: invalid},
		{name: "rule value", node: rule(invalid)},
		{name: "array element", node: ast.ArrayTerm(invalid)},
		{name: "object key", node: ast.ObjectTerm(ast.Item(invalid, ast.IntNumberTerm(1)))},
		{name: "ref key", node: ast.RefTerm(ast.VarTerm("input"), invalid)},
		{name: "template string part", node: ast.TemplateStringTerm(false, invalid)},
		{name: "multi-line template string part", node: ast.TemplateStringTerm(true, invalid)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Ast(tc.node)
			if err == nil {
				t.Fatalf("expected an error, got:\n%s", got)
			}
			if !strings.Contains(err.Error(), "not valid UTF-8") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// Strings without a location are written from their value, so non-printable
// characters must come out as escapes Rego accepts.
func TestFormatAstNonPrintableStrings(t *testing.T) {
	for _, s := range []string{"\u0007", "\u000b", "\u007f", "\ufeff", "\u200b", "\u202e", "\U000e0001", "é😀"} {
		t.Run(fmt.Sprintf("%q", s), func(t *testing.T) {
			got, err := Ast(ast.ArrayTerm(ast.StringTerm(s), ast.RefTerm(ast.VarTerm("input"), ast.StringTerm(s))))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			term, err := ast.ParseTerm(string(got))
			if err != nil {
				t.Fatalf("output %s is not valid Rego: %v", got, err)
			}
			want := ast.ArrayTerm(ast.StringTerm(s), ast.RefTerm(ast.VarTerm("input"), ast.StringTerm(s)))
			if !term.Equal(want) {
				t.Fatalf("output %s parses to %v, want %v", got, term, want)
			}
		})
	}
}

func TestFormatV0Source(t *testing.T) {
	regoFiles, err := filepath.Glob("testfiles/v0/*.rego")
	if err != nil {
		panic(err)
	}

	for _, rego := range regoFiles {
		t.Run(rego, func(t *testing.T) {
			contents, err := os.ReadFile(rego)
			if err != nil {
				t.Fatalf("Failed to read rego source: %v", err)
			}

			expected, err := os.ReadFile(rego + ".formatted")
			if err != nil {
				t.Fatalf("Failed to read expected rego source: %v", err)
			}

			popts := ast.ParserOptions{
				RegoVersion: ast.RegoV0,
			}
			opts := Opts{
				RegoVersion:   ast.RegoV0,
				ParserOptions: &popts,
			}

			formatted, err := SourceWithOpts(rego, contents, opts)
			if err != nil {
				t.Fatalf("Failed to format file: %v", err)
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
			}

			formattedModule, err := ast.ParseModuleWithOpts(rego+".tmp", string(formatted), popts)
			if err != nil {
				t.Fatalf("Failed to parse formatted bytes: %v", err)
			}

			if expASTPreserved(rego) {
				module := ast.MustParseModuleWithOpts(string(contents), popts)
				if !module.Equal(formattedModule) {
					t.Fatalf("Expected formatting to preserve the AST, but got:\n\n%v\n\nexpected:\n\n%v", formattedModule, module)
				}
			}

			formatted, err = SourceWithOpts(rego, formatted, opts)
			if err != nil {
				t.Fatal("Failed to double format file")
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
			}

		})
	}
}

func TestFormatV1Source(t *testing.T) {
	regoFiles, err := filepath.Glob("testfiles/v1/*.rego")
	if err != nil {
		panic(err)
	}

	for _, rego := range regoFiles {
		t.Run(rego, func(t *testing.T) {
			contents, err := os.ReadFile(rego)
			if err != nil {
				t.Fatalf("Failed to read rego source: %v", err)
			}

			expected, err := os.ReadFile(rego + ".formatted")
			if err != nil {
				t.Fatalf("Failed to read expected rego source: %v", err)
			}

			popts := ast.ParserOptions{
				RegoVersion: ast.RegoV1,
			}
			opts := Opts{
				RegoVersion:   ast.RegoV1,
				ParserOptions: &popts,
			}

			formatted, err := SourceWithOpts(rego, contents, opts)
			if err != nil {
				t.Fatalf("Failed to format file: %v", err)
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
			}

			formattedModule, err := ast.ParseModuleWithOpts(rego+".tmp", string(formatted), popts)
			if err != nil {
				t.Fatalf("Failed to parse formatted bytes: %v", err)
			}

			if expASTPreserved(rego) {
				module := ast.MustParseModuleWithOpts(string(contents), popts)
				if !module.Equal(formattedModule) {
					t.Fatalf("Expected formatting to preserve the AST, but got:\n\n%v\n\nexpected:\n\n%v", formattedModule, module)
				}
			}

			formatted, err = SourceWithOpts(rego, formatted, opts)
			if err != nil {
				t.Fatal("Failed to double format file")
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
			}

		})
	}
}

func TestFormatV2Source(t *testing.T) {
	regoFiles, err := filepath.Glob("testfiles/v2/*.rego")
	if err != nil {
		panic(err)
	}

	for _, rego := range regoFiles {
		t.Run(rego, func(t *testing.T) {
			contents, err := os.ReadFile(rego)
			if err != nil {
				t.Fatalf("Failed to read rego source: %v", err)
			}

			expected, err := os.ReadFile(rego + ".formatted")
			if err != nil {
				t.Fatalf("Failed to read expected rego source: %v", err)
			}

			popts := ast.ParserOptions{
				RegoVersion: ast.RegoV2,
			}
			opts := Opts{
				RegoVersion:   ast.RegoV2,
				ParserOptions: &popts,
			}

			formatted, err := SourceWithOpts(rego, contents, opts)
			if err != nil {
				t.Fatalf("Failed to format file: %v", err)
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
			}

			formattedModule, err := ast.ParseModuleWithOpts(rego+".tmp", string(formatted), popts)
			if err != nil {
				t.Fatalf("Failed to parse formatted bytes: %v", err)
			}

			if expASTPreserved(rego) {
				module := ast.MustParseModuleWithOpts(string(contents), popts)
				if !module.Equal(formattedModule) {
					t.Fatalf("Expected formatting to preserve the AST, but got:\n\n%v\n\nexpected:\n\n%v", formattedModule, module)
				}
			}

			formatted, err = SourceWithOpts(rego, formatted, opts)
			if err != nil {
				t.Fatal("Failed to double format file")
			}

			if ln, at := differsAt(formatted, expected); ln != 0 {
				t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
			}

		})
	}
}

// astAlteringTestFiles are the test files where formatting is expected to
// change the AST. For all other test files, formatting must preserve it.
var astAlteringTestFiles = map[string]bool{
	// Imports are sorted.
	"testfiles/v0/test.rego": true,
	"testfiles/v0/test_in_operator_with_all_keywords_import.rego": true,
	"testfiles/v0/test_keywords_in_refs.rego":                     true,
	"testfiles/v0/test_keywords_in_refs_keep_brackets.rego":       true,

	// The `future.keywords.in` import is added.
	"testfiles/v0/test_in_operator_without_import.rego": true,

	// `if` is dropped from the rule head, making `q[1] = y` parse as a partial
	// object rule rather than a ref head rule.
	"testfiles/v0/test_ref_heads.rego": true,

	// Rule head `=` is rewritten to `:=`.
	"testfiles/v1/test_contains.rego":                          true,
	"testfiles/v1/test_contains_if.rego":                       true,
	"testfiles/v1/test_every.rego":                             true,
	"testfiles/v1/test_functions.rego":                         true,
	"testfiles/v1/test_future_kw_import.rego":                  true,
	"testfiles/v1/test_if.rego":                                true,
	"testfiles/v1/test_in_operator_with_parenthesis.rego":      true,
	"testfiles/v1/test_issue_2299.rego":                        true,
	"testfiles/v1/test_issue_3836.rego":                        true,
	"testfiles/v1/test_issue_5449.rego":                        true,
	"testfiles/v1/test_issue_5449_with_contains_ref_rule.rego": true,
	"testfiles/v1/test_issue_5449_with_ref_rule.rego":          true,
	"testfiles/v1/test_issue_5798.rego":                        true,
	"testfiles/v1/test_ref_heads.rego":                         true,
	"testfiles/v1/test_unicode.rego":                           true,
	"testfiles/v1/test_with.rego":                              true,

	// Imports are sorted.
	"testfiles/v1/test_keywords_in_refs.rego":               true,
	"testfiles/v1/test_keywords_in_refs_keep_brackets.rego": true,

	// The `rego.v1` import is dropped.
	"testfiles/v1/test_rego_v1.rego": true,

	// The `rego.v1` and `future.keywords` imports covered by `rego.v2` are dropped.
	"testfiles/v0/test_rego_v2_redundant_imports.rego": true,
	"testfiles/v1/test_rego_v2_redundant_imports.rego": true,

	// Imports are sorted.
	"testfiles/v2/test_directive_imports.rego": true,

	// Constant template string expressions are folded into string parts.
	"testfiles/v1/test_template_strings.rego": true,

	// Rule head `=` is rewritten to `:=`, imports are sorted, and calls in
	// expression position are rewritten to infix comparisons.
	"testfiles/v1/test.rego": true,
}

func expASTPreserved(rego string) bool {
	return !astAlteringTestFiles[filepath.ToSlash(rego)]
}

func TestFormatV0SourceToRegoV1(t *testing.T) {
	regoFiles, err := filepath.Glob("testfiles/v0_to_v1/*.rego")
	if err != nil {
		panic(err)
	}

	for _, rego := range regoFiles {
		t.Run(rego, func(t *testing.T) {
			contents, err := os.ReadFile(rego)
			if err != nil {
				t.Fatalf("Failed to read rego source: %v", err)
			}

			errorExpected := false
			expected, err := os.ReadFile(rego + ".formatted")
			if err != nil {
				if os.IsNotExist(err) {
					errorExpected = true
					expected, err = os.ReadFile(rego + ".error")
					if err != nil {
						t.Fatalf("Failed to read expected error source: %v", err)
					}
				}
				if !errorExpected {
					t.Fatalf("Failed to read expected rego source: %v", err)
				}
			}

			sourceOpts := Opts{
				RegoVersion: ast.RegoV0CompatV1, // Target syntax is v0 compat v1
				ParserOptions: &ast.ParserOptions{
					RegoVersion: ast.RegoV0, // Original syntax is v0
				},
			}
			targetOpts := Opts{
				RegoVersion: ast.RegoV0CompatV1, // Target syntax is v0 compat v1
			}

			if errorExpected {
				formatted, err := SourceWithOpts(rego, contents, sourceOpts)

				if err == nil {
					t.Fatalf("Expected error, got: %s", formatted)
				}
				if err.Error() != string(expected) {
					t.Fatalf("Expected error:\n\n'%s'\n\ngot:\n\n'%s'", expected, err.Error())
				}
			} else {
				formatted, err := SourceWithOpts(rego, contents, sourceOpts)

				if err != nil {
					t.Fatalf("Failed to format file: %v", err)
				}

				if ln, at := differsAt(formatted, expected); ln != 0 {
					t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
				}

				if _, err := ast.ParseModule(rego+".tmp", string(formatted)); err != nil {
					t.Fatalf("Failed to parse formatted bytes: %v", err)
				}

				formatted, err = SourceWithOpts(rego, formatted, targetOpts)
				if err != nil {
					t.Fatalf("Failed to double format file: %s", err)
				}

				if ln, at := differsAt(formatted, expected); ln != 0 {
					t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
				}

				// rego-v1 formatted code is still compliant with v0, and should not be changed if formatted as such
				formatted, err = SourceWithOpts(rego, formatted, targetOpts)
				if err != nil {
					t.Fatalf("Failed to double format file as v0: %s", err)
				}

				if ln, at := differsAt(formatted, expected); ln != 0 {
					t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
				}
			}
		})
	}
}

func TestFormatSourceToRegoV2Compatible(t *testing.T) {
	tests := []struct {
		dir         string
		regoVersion ast.RegoVersion
	}{
		{dir: "testfiles/v0_to_v2", regoVersion: ast.RegoV0},
		{dir: "testfiles/v1_to_v2", regoVersion: ast.RegoV1},
	}

	for _, tc := range tests {
		span, err := ast.NewRegoVersionSpan(tc.regoVersion, ast.RegoV2)
		if err != nil {
			t.Fatal(err)
		}

		regoFiles, err := filepath.Glob(tc.dir + "/*.rego")
		if err != nil {
			t.Fatal(err)
		}

		for _, rego := range regoFiles {
			t.Run(rego, func(t *testing.T) {
				contents, err := os.ReadFile(rego)
				if err != nil {
					t.Fatalf("Failed to read rego source: %v", err)
				}

				opts := Opts{
					RegoVersionSpan: span,
					ParserOptions:   &ast.ParserOptions{RegoVersion: tc.regoVersion},
				}

				if expErr, err := os.ReadFile(rego + ".error"); err == nil {
					formatted, err := SourceWithOpts(rego, contents, opts)
					if err == nil {
						t.Fatalf("Expected error, got: %s", formatted)
					}
					if err.Error() != string(expErr) {
						t.Fatalf("Expected error:\n\n'%s'\n\ngot:\n\n'%s'", expErr, err.Error())
					}
					return
				}

				expected, err := os.ReadFile(rego + ".formatted")
				if err != nil {
					t.Fatalf("Failed to read expected rego source: %v", err)
				}

				formatted, err := SourceWithOpts(rego, contents, opts)
				if err != nil {
					t.Fatalf("Failed to format file: %v", err)
				}

				if ln, at := differsAt(formatted, expected); ln != 0 {
					t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
				}

				for _, v := range []ast.RegoVersion{span.Min(), span.Max()} {
					if _, err := ast.ParseModuleWithOpts(rego+".tmp", string(formatted), ast.ParserOptions{RegoVersion: v}); err != nil {
						t.Fatalf("Failed to parse formatted bytes as %v: %v", v, err)
					}
				}

				formatted, err = SourceWithOpts(rego, formatted, opts)
				if err != nil {
					t.Fatalf("Failed to double format file: %s", err)
				}

				if ln, at := differsAt(formatted, expected); ln != 0 {
					t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
				}
			})
		}
	}
}

func TestSourceWithOptsRegoV2(t *testing.T) {
	v1v2, err := ast.NewRegoVersionSpan(ast.RegoV1, ast.RegoV2)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		note        string
		regoVersion ast.RegoVersion
		span        *ast.RegoVersionSpan // [v2, v2] if nil
		src         string
		drop        bool
		exp         string
	}{
		{
			note:        "v0, kept",
			regoVersion: ast.RegoV0,
			src: `package test
import rego.v1
import future.keywords.in
p if 1 in input.xs`,
			exp: `package test

import future.keywords.in
import rego.v1

p if 1 in input.xs
`,
		},
		{
			note:        "v0, dropped",
			regoVersion: ast.RegoV0,
			drop:        true,
			src: `package test
import rego.v1
import future.keywords.in
p if 1 in input.xs`,
			exp: `package test

p if 1 in input.xs
`,
		},
		{
			note:        "v1, dropped",
			regoVersion: ast.RegoV1,
			drop:        true,
			src: `package test
import rego.v1
import rego.v2
import future.keywords
import future.keywords.and
import data.x
p if input.a and x`,
			exp: `package test

import data.x

p if input.a and x
`,
		},
		{
			note:        "v2, kept",
			regoVersion: ast.RegoV2,
			src: `package test
import rego.v1
import rego.v2
import future.keywords
import future.keywords.and
import data.x
p if input.a and x`,
			exp: `package test

import data.x
import future.keywords
import future.keywords.and
import rego.v1
import rego.v2

p if input.a and x
`,
		},
		{
			note:        "v2, dropped",
			regoVersion: ast.RegoV2,
			drop:        true,
			src: `package test
import rego.v1
import rego.v2
import future.keywords
import future.keywords.and
import data.x
p if input.a and x`,
			exp: `package test

import data.x

p if input.a and x
`,
		},
		{
			note:        "v1, not set",
			regoVersion: ast.RegoV1,
			src: `package test
p if { x := false; not {x} }`,
			exp: `package test

p if {
	x := false
	not ({x})
}
`,
		},
		{
			note:        "v1 to [v1, v2], dropped",
			regoVersion: ast.RegoV1,
			span:        &v1v2,
			drop:        true,
			src: `package test
import rego.v1
import future.keywords.and
import data.x
p if input.a and x`,
			exp: `package test

import data.x
import rego.v2

p if input.a and x
`,
		},
	}

	setters := map[string]func(*Opts, bool){
		"DropRedundantDirectiveImports": func(o *Opts, v bool) { o.DropRedundantDirectiveImports = v },
		"DropV0Imports":                 func(o *Opts, v bool) { o.DropV0Imports = v },
	}

	for _, tc := range tests {
		span := ast.RegoVersionSpanOf(ast.RegoV2)
		if tc.span != nil {
			span = *tc.span
		}

		for field, set := range setters {
			t.Run(tc.note+"/"+field, func(t *testing.T) {
				opts := Opts{
					RegoVersionSpan: span,
					ParserOptions:   &ast.ParserOptions{RegoVersion: tc.regoVersion},
				}
				set(&opts, tc.drop)

				formatted, err := SourceWithOpts("test.rego", []byte(tc.src), opts)
				if err != nil {
					t.Fatalf("Unexpected error: %v", err)
				}
				if string(formatted) != tc.exp {
					t.Fatalf("Expected:\n\n%s\n\ngot:\n\n%s", tc.exp, formatted)
				}
			})
		}
	}
}

func TestSourceWithOptsRegoVersionSpanPrecedence(t *testing.T) {
	formatted, err := SourceWithOpts("test.rego", []byte("package test\np if { not {input.x} }"), Opts{
		RegoVersion:     ast.RegoV0,
		RegoVersionSpan: ast.RegoVersionSpanOf(ast.RegoV2),
		ParserOptions:   &ast.ParserOptions{RegoVersion: ast.RegoV1},
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if exp := "package test\n\np if not ({input.x})\n"; string(formatted) != exp {
		t.Fatalf("Expected:\n\n%s\n\ngot:\n\n%s", exp, formatted)
	}
}

func TestFormatAST(t *testing.T) {
	cases := []struct {
		note        string
		regoVersion ast.RegoVersion
		toFmt       any
		expected    string
	}{
		{
			note:     "var",
			toFmt:    ast.Var(`foo`),
			expected: "foo",
		},
		{
			note: "string",
			toFmt: &ast.Term{
				Value:    ast.String("foo"),
				Location: &ast.Location{Text: []byte(`"foo"`)},
			},
			expected: `"foo"`,
		},
		{
			note: "string, raw",
			toFmt: &ast.Term{
				Value:    ast.String(`foo`),
				Location: &ast.Location{Text: []byte("`foo`")},
			},
			expected: "`foo`",
		},
		{
			note:     "var wildcard",
			toFmt:    ast.Var(`$12`),
			expected: "_",
		},
		{
			note: "string with wildcard prefix",
			toFmt: &ast.Term{
				Value:    ast.String("$01"),
				Location: &ast.Location{Text: []byte(`"$01"`)},
			},
			expected: `"$01"`,
		},
		{
			note:     "ref var only",
			toFmt:    ast.MustParseRef(`data.foo`),
			expected: "data.foo",
		},
		{
			note:     "ref multi vars",
			toFmt:    ast.MustParseRef(`data.foo.bar.baz`),
			expected: "data.foo.bar.baz",
		},
		{
			note:     "ref with string",
			toFmt:    ast.MustParseRef(`data["foo"]`),
			expected: `data.foo`,
		},
		{
			note:     "ref multi string",
			toFmt:    ast.MustParseRef(`data["foo"]["bar"]["baz"]`),
			expected: `data.foo.bar.baz`,
		},
		{
			note:     "ref with string needs brackets",
			toFmt:    ast.MustParseRef(`data["foo my-var\nbar"]`),
			expected: `data["foo my-var\nbar"]`,
		},
		{
			note:     "ref multi string needs brackets",
			toFmt:    ast.MustParseRef(`data["foo my-var"]["bar"]["almost.baz"]`),
			expected: `data["foo my-var"].bar["almost.baz"]`,
		},
		{
			note:     "ref var wildcard",
			toFmt:    ast.MustParseRef(`data.foo[_]`),
			expected: "data.foo[_]",
		},
		{
			note:     "ref var wildcard",
			toFmt:    ast.MustParseRef(`foo[_]`),
			expected: "foo[_]",
		},
		{
			note:     "ref string with wildcard prefix",
			toFmt:    ast.MustParseRef(`foo["$01"]`),
			expected: `foo["$01"]`,
		},
		{
			note:     "nested ref var wildcard",
			toFmt:    ast.MustParseRef(`foo[bar[baz[_]]]`),
			expected: "foo[bar[baz[_]]]",
		},
		{
			note:     "ref mixed",
			toFmt:    ast.MustParseRef(`foo["bar"].baz[_]["bar-2"].qux`),
			expected: `foo.bar.baz[_]["bar-2"].qux`,
		},
		{
			note:     "ref empty",
			toFmt:    ast.Ref{},
			expected: ``,
		},
		{
			note:     "ref nil",
			toFmt:    ast.Ref(nil),
			expected: ``,
		},
		{
			note:     "ref operator",
			toFmt:    ast.MustParseRef(`foo[count(foo) - 1]`),
			expected: `foo[count(foo) - 1]`,
		},
		{
			note:     "x in xs",
			toFmt:    ast.Member.Call(ast.VarTerm("x"), ast.VarTerm("xs")),
			expected: `x in xs`,
		},
		{
			note:     "x, y in xs",
			toFmt:    ast.MemberWithKey.Call(ast.VarTerm("x"), ast.VarTerm("y"), ast.VarTerm("xs")),
			expected: `(x, y in xs)`,
		},
		{
			note: "some x in xs",
			toFmt: ast.NewExpr(&ast.SomeDecl{Symbols: []*ast.Term{
				ast.Member.Call(ast.VarTerm("x"), ast.VarTerm("xs")),
			}}),
			expected: `some x in xs`,
		},
		{
			note: "some x, y in xs",
			toFmt: ast.NewExpr(&ast.SomeDecl{Symbols: []*ast.Term{
				ast.MemberWithKey.Call(ast.VarTerm("x"), ast.VarTerm("y"), ast.VarTerm("xs")),
			}}),
			expected: `some x, y in xs`,
		},
		{
			note:        "v0, every adds import if missing",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
			p {
				every k, v in [1, 2] { k != v }
			}`,
				ast.ParserOptions{
					RegoVersion:    ast.RegoV0,
					FutureKeywords: []string{"every"},
				}),
			expected: `package test

import future.keywords.every

p {
	every k, v in [1, 2] { k != v }
}`,
		},
		{
			note:        "v1, every doesn't add import if missing",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
			p if {
				every k, v in [1, 2] { k != v }
			}`,
				ast.ParserOptions{RegoVersion: ast.RegoV1}),
			expected: `package test

p if {
	every k, v in [1, 2] { k != v }
}`,
		},
		{
			note:        "v0: every does not add import if all future KWs are there",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
			import future.keywords
			p {
				every k, v in [1, 2] { k != v }
			}`,
				ast.ParserOptions{
					FutureKeywords: []string{"every"},
					RegoVersion:    ast.RegoV0,
				}),
			expected: `package test

import future.keywords

p if {
	every k, v in [1, 2] { k != v }
}`,
		},
		{
			note:        "v0: every does not add import if already present",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
			import future.keywords
			p {
				every k, v in [1, 2] { k != v }
			}`,
				ast.ParserOptions{
					FutureKeywords: []string{"every"},
					RegoVersion:    ast.RegoV0,
				}),
			expected: `package test

import future.keywords

p if {
	every k, v in [1, 2] { k != v }
}`,
		},
		{
			note: "body shared wildcard",
			toFmt: ast.Body{
				&ast.Expr{
					Index: 0,
					Terms: []*ast.Term{
						ast.RefTerm(ast.VarTerm("eq")),
						ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("arr"), ast.VarTerm("$01"), ast.StringTerm("some key"), ast.VarTerm("$02")),
						ast.VarTerm("bar"),
					},
				},
				&ast.Expr{
					Index: 1,
					Location: &ast.Location{
						Row: 2,
						Col: 1,
					},
					Terms: []*ast.Term{
						ast.RefTerm(ast.VarTerm("eq")),
						ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("arr"), ast.VarTerm("$01"), ast.StringTerm("bar")),
						ast.VarTerm("qux"),
					},
				},
				&ast.Expr{
					Index: 1,
					Location: &ast.Location{
						Row: 2,
						Col: 1,
					},
					Terms: []*ast.Term{
						ast.RefTerm(ast.VarTerm("eq")),
						ast.RefTerm(ast.VarTerm("foo"), ast.VarTerm("$03"), ast.VarTerm("$01"), ast.StringTerm("bar")),
						ast.RefTerm(ast.VarTerm("bar"), ast.VarTerm("$03"), ast.VarTerm("$04"), ast.VarTerm("$01"), ast.StringTerm("bar")),
					},
				},
			},
			expected: `input.arr[_01]["some key"][_] = bar
input.arr[_01].bar = qux
foo[_03][_01].bar = bar[_03][_][_01].bar
`,
		},
		{
			note: "body shared wildcard - ref head",
			toFmt: ast.Body{
				&ast.Expr{
					Index: 0,
					Terms: ast.VarTerm("$x"),
				},
				&ast.Expr{
					Index: 1,
					Terms: ast.RefTerm(ast.VarTerm("$x"), ast.VarTerm("y")),
				},
			},
			expected: `_x
_x[y]`,
		},
		{
			note: "body shared wildcard - nested ref",
			toFmt: ast.Body{
				&ast.Expr{
					Index: 0,
					Terms: ast.VarTerm("$x"),
				},
				&ast.Expr{
					Index: 1,
					Terms: ast.RefTerm(ast.VarTerm("a"), ast.RefTerm(ast.VarTerm("$x"), ast.VarTerm("y"))),
				},
			},
			expected: `_x
a[_x[y]]`,
		},
		{
			note: "body shared wildcard - nested ref array",
			toFmt: ast.Body{
				&ast.Expr{
					Index: 0,
					Terms: ast.VarTerm("$x"),
				},
				&ast.Expr{
					Index: 1,
					Terms: ast.RefTerm(ast.VarTerm("a"), ast.RefTerm(ast.VarTerm("$x"), ast.VarTerm("y"), ast.ArrayTerm(ast.VarTerm("z"), ast.VarTerm("w")))),
				},
			},
			expected: `_x
a[_x[y][[z, w]]]`,
		},
		{
			note: "expr with wildcard that has a default location",
			toFmt: func() *ast.Expr {
				expr := ast.MustParseExpr(`["foo", _] = split(input.foo, ":")`)
				ast.WalkTerms(expr, func(term *ast.Term) bool {
					v, ok := term.Value.(ast.Var)
					if ok && v.IsWildcard() {
						term.Location = defaultLocation(term)
						return true
					}
					term.Location.File = "foo.rego"
					term.Location.Row = 2
					return false
				})
				return expr
			}(),
			expected: `["foo", _] = split(input.foo, ":")`,
		},
		{
			note: "expr all terms having empty-file locations",
			toFmt: ast.MustParseExpr(`[
					"foo",
					_
					] = split(input.foo, ":")`),
			expected: `
[
	"foo",
	_,
] = split(input.foo, ":")`,
		},
		{
			note: "expr where all terms having empty-file locations, and one is a default location",
			toFmt: func() *ast.Expr {
				expr := ast.MustParseExpr(`
["foo", __local1__] = split(input.foo, ":")`)
				ast.WalkTerms(expr, func(term *ast.Term) bool {
					if ast.VarTerm("__local1__").Equal(term) {
						term.Location = defaultLocation(term)
						return true
					}
					return false
				})
				return expr
			}(),
			expected: `["foo", __local1__] = split(input.foo, ":")`,
		},
		{
			note: "expr where generated var has an AST location not matching its source location",
			toFmt: func() *ast.Expr {
				e := ast.MustParseExpr(`__local0__ = concat(",", [__local1__])`)
				ast.WalkTerms(e, func(t *ast.Term) bool {
					t.Location.File = "t.rego"
					return false
				})
				// mangling that may happen in PE
				return ast.Concat.Expr(
					e.Operand(1).Value.(ast.Call)[1],
					e.Operand(1).Value.(ast.Call)[2],
					e.Operand(0),
				).SetLocation(e.Location)
			}(),
			expected: `concat(",", [__local1__], __local0__)`,
		},
		{
			note: "template-string",
			toFmt: ast.TemplateStringTerm(false,
				ast.StringTerm("foo "),
				&ast.Expr{
					Terms: ast.VarTerm("x"),
				},
				ast.StringTerm(" "),
				&ast.Expr{
					Terms: ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("y")),
				},
				ast.StringTerm(" \n "),
				&ast.Expr{
					Terms: ast.Round.Call(ast.NumberTerm("1.2")),
				},
			),
			expected: `$"foo {x} {input.y} \n {round(1.2)}"`,
		},
		{
			note: "template-string, multi-line",
			toFmt: ast.TemplateStringTerm(true,
				ast.StringTerm(`foo `),
				&ast.Expr{
					Terms: ast.VarTerm("x"),
				},
				ast.StringTerm(` `),
				&ast.Expr{
					Terms: ast.RefTerm(ast.VarTerm("input"), ast.StringTerm("y")),
				},
				ast.StringTerm(` 
 `),
				&ast.Expr{
					Terms: ast.Round.Call(ast.NumberTerm("1.2")),
				},
			),
			expected: "$`foo {x} {input.y} \n {round(1.2)}`",
		},
		{
			note: "template-string, single-line, string template-expressions",
			toFmt: ast.TemplateStringTerm(false,
				ast.StringTerm("foo "),
				&ast.Expr{
					Terms: &ast.Term{
						Value:    ast.String("bar"),
						Location: &ast.Location{Text: []byte(`"bar"`)},
					},
				},
				ast.StringTerm(" "),
				&ast.Expr{
					Terms: &ast.Term{
						Value:    ast.String(`baz`),
						Location: &ast.Location{Text: []byte("`baz`")},
					},
				},
			),
			expected: `$"foo {"bar"} {` + "`baz`" + `}"`,
		},
		{
			note: "template-string, multi-line, string template-expressions",
			toFmt: ast.TemplateStringTerm(true,
				ast.StringTerm("foo "),
				&ast.Expr{
					Terms: &ast.Term{
						Value:    ast.String("bar"),
						Location: &ast.Location{Text: []byte(`"bar"`)},
					},
				},
				ast.StringTerm(" "),
				&ast.Expr{
					Terms: &ast.Term{
						Value:    ast.String(`baz`),
						Location: &ast.Location{Text: []byte("`baz`")},
					},
				},
			),
			expected: "$`foo {\"bar\"} {`baz`}`",
		},
		{
			note: "template-string, left curly in string part",
			toFmt: ast.TemplateStringTerm(false,
				ast.StringTerm(`allow if { `),
				&ast.Expr{
					Terms: ast.VarTerm("x"),
				},
				ast.StringTerm(" }"),
			),
			expected: `$"allow if \{ {x} }"`,
		},
		{
			note: "template-string, multi-line, left curly in string part",
			toFmt: ast.TemplateStringTerm(true,
				ast.StringTerm("allow if {\n\t"),
				&ast.Expr{
					Terms: ast.VarTerm("x"),
				},
				ast.StringTerm("\n}"),
			),
			expected: "$`allow if \\{\n\t{x}\n}`",
		},
		{
			note:        "v0, not-body adds import if missing",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					not 1 + input.x == 2
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"not"},
				}),
			expected: `package test

import future.keywords.not

p {
	not 1 + input.x == 2
}`,
		},
		{
			note:        "v1, not-body adds import if missing",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					not 1 + input.x == 2
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"not"},
				}),
			expected: `package test

import future.keywords.not

p if {
	not 1 + input.x == 2
}`,
		},
		{
			note:        "v1, not-body explicit single expression round-trips",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				import future.keywords.not
				p if {
					not {input.x == 1}
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"not"},
				}),
			expected: `package test

import future.keywords.not

p if {
	not { input.x == 1 }
}`,
		},
		{
			note:        "v1, not-body multi expression",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				import future.keywords.not
				p if {
					not {
						input.x == 1
						input.y == 2
					}
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"not"},
				}),
			expected: `package test

import future.keywords.not

p if {
	not {
		input.x == 1
		input.y == 2
	}
}`,
		},
		{
			note:        "v1, not-body implicit single expression stays inline",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				import future.keywords.not
				p if {
					not input.x == 1
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"not"},
				}),
			expected: `package test

import future.keywords.not

p if {
	not input.x == 1
}`,
		},
		{
			note:        "v0, and adds import if missing",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					input.a and input.b
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"and"},
				}),
			expected: `package test

import future.keywords.and

p {
	input.a and input.b
}`,
		},
		{
			note:        "v1, and adds import if missing",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					input.a and input.b
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"and"},
				}),
			expected: `package test

import future.keywords.and

p if {
	input.a and input.b
}`,
		},
		{
			note:        "v0, or adds import if missing",
			regoVersion: ast.RegoV0,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					input.a or input.b
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"or"},
				}),
			expected: `package test

import future.keywords.or

p {
	input.a or input.b
}`,
		},
		{
			note:        "v1, or adds import if missing",
			regoVersion: ast.RegoV1,
			toFmt: ast.MustParseModuleWithOpts(`package test
				p if {
					input.a or input.b
				}`,
				ast.ParserOptions{
					FutureKeywords: []string{"or"},
				}),
			expected: `package test

import future.keywords.or

p if {
	input.a or input.b
}`,
		},
		{
			note: "logical chain, no locations",
			toFmt: ast.NewExpr(&ast.LogicalAnd{
				Lhs: ast.NewBody(ast.NewExpr(&ast.LogicalOr{
					Lhs: ast.NewBody(ast.MustParseExpr("input.a")),
					Rhs: ast.NewBody(ast.MustParseExpr("input.b")),
				})),
				Rhs: ast.NewBody(ast.MustParseExpr("input.c")),
			}),
			expected: `(input.a or input.b) and input.c`,
		},
		{
			note: "logical chain, explicit operand bodies, no locations",
			toFmt: ast.NewExpr(&ast.LogicalOr{
				Lhs: ast.Body{
					ast.MustParseExpr("input.a"),
					ast.MustParseExpr("input.b"),
				},
				ExplicitLhs: true,
				Rhs:         ast.NewBody(ast.MustParseExpr("input.c")),
				ExplicitRhs: true,
			}),
			expected: `{ input.a; input.b } or { input.c }`,
		},
		{
			note: "logical chain, brace-led implicit operands, no locations",
			toFmt: ast.NewExpr(&ast.LogicalAnd{
				Lhs: ast.NewBody(ast.NewExpr(ast.ObjectTerm(
					[2]*ast.Term{ast.StringTerm("a"), ast.NumberTerm("1")}))),
				Rhs: ast.NewBody(ast.NewExpr(ast.SetTerm(ast.VarTerm("x")))),
			}),
			expected: `({"a": 1}) and ({x})`,
		},
		{
			note: "negated logical expression, no locations",
			toFmt: ast.NewExpr(&ast.LogicalOr{
				Lhs: ast.NewBody(ast.MustParseExpr("input.a")),
				Rhs: ast.NewBody(ast.MustParseExpr("input.b")),
			}).Complement(),
			expected: `not (input.a or input.b)`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			bs, err := AstWithOpts(tc.toFmt, Opts{
				RegoVersion: tc.regoVersion,
				ParserOptions: &ast.ParserOptions{
					RegoVersion: tc.regoVersion,
				},
			})
			if err != nil {
				t.Fatalf("Unexpected error: %s", err)
			}
			expected := strings.TrimSpace(tc.expected)
			actual := strings.TrimSpace(string(bs))
			if actual != expected {
				t.Fatalf("Expected:\n\n%q\n\nGot:\n\n%q\n\n", expected, actual)
			}
		})

		// consistency check: disregarding source locations, it shouldn't panic
		t.Run("no_loc/"+tc.note, func(t *testing.T) {
			if _, err := AstWithOpts(tc.toFmt, Opts{IgnoreLocations: true}); err != nil {
				t.Fatalf("Unexpected error: %s", err)
			}
		})
	}
}

func TestFormatAST_Error(t *testing.T) {
	cases := []struct {
		note        string
		regoVersion ast.RegoVersion
		toFmt       any
		expErr      string
	}{
		{
			note:   "package with only data term",
			toFmt:  &ast.Package{Path: ast.Ref{ast.DefaultRootDocument}},
			expErr: `rego_format_error: invalid package path: data`,
		},
		{
			note: "module with package with only data term",
			toFmt: &ast.Module{
				Package: &ast.Package{Path: ast.Ref{ast.DefaultRootDocument}},
			},
			expErr: `rego_format_error: invalid package path: data`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			_, err := AstWithOpts(tc.toFmt, Opts{
				RegoVersion: tc.regoVersion,
				ParserOptions: &ast.ParserOptions{
					RegoVersion: tc.regoVersion,
				},
			})
			if err == nil {
				t.Fatal("Expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.expErr) {
				t.Fatalf("Expected error to contain:\n\n%q\n\ngot:\n\n%q", tc.expErr, err.Error())
			}
		})
	}
}

func TestFormatAddedImportsPrecedeRules(t *testing.T) {
	// Partial evaluation drops the imports and emits rules at line 1, so the
	// formatter has to add an import for every keyword the rules use.
	cases := []struct {
		note   string
		module string
	}{
		{
			note:   "and and or",
			module: "package t\n\nimport future.keywords.and\nimport future.keywords.or\n\nallow if input.a and input.b or input.c\n",
		},
		{
			note:   "and and not",
			module: "package t\n\nimport future.keywords.and\nimport future.keywords.not\n\nallow if not (input.a) and input.b\n",
		},
		{
			note:   "or and not",
			module: "package t\n\nimport future.keywords.not\nimport future.keywords.or\n\nallow if not (input.a) or input.b\n",
		},
		{
			note:   "rego.v2, and and or",
			module: "package t\n\nimport rego.v2\n\nallow if input.a and input.b or input.c\n",
		},
		{
			note:   "rego.v2, not body and or",
			module: "package t\n\nimport rego.v2\n\nallow if not { input.a; input.b or input.c }\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			module := ast.MustParseModule(tc.module)
			module.Imports = nil
			for _, rule := range module.Rules {
				rule.SetLoc(ast.NewLocation(rule.Loc().Text, "", 1, 1))
			}

			formatted, err := Ast(module)
			if err != nil {
				t.Fatalf("Unexpected error: %s", err)
			}

			if _, err := ast.ParseModule("formatted.rego", string(formatted)); err != nil {
				t.Fatalf("Expected formatted module to parse, got %s:\n\n%s", err, formatted)
			}
		})
	}
}

func TestFormatDeepCopy(t *testing.T) {

	original := ast.Body{
		&ast.Expr{
			Index: 0,
			Terms: ast.VarTerm("$x"),
		},
		&ast.Expr{
			Index: 1,
			Terms: ast.RefTerm(ast.VarTerm("$x"), ast.VarTerm("y")),
		},
	}

	cpy := original.Copy()

	_, err := Ast(original)
	if err != nil {
		t.Fatal(err)
	}

	if !cpy.Equal(original) {
		t.Fatal("expected original to be unmodified")
	}

}

func differsAt(a, b []byte) (int, int) {
	if bytes.Equal(a, b) {
		return 0, 0
	}
	minLen := min(len(a), len(b))
	ln := 1
	for i := range minLen {
		if a[i] == '\n' {
			ln++
		}
		if a[i] != b[i] {
			return ln, i
		}
	}
	return ln, minLen - 1
}

func prefixWithLineNumbers(bs []byte) []byte {
	raw := string(bs)
	lines := strings.Split(raw, "\n")
	format := fmt.Sprintf("%%%dd %%s", len(strconv.Itoa(len(lines)+1)))
	for i, line := range lines {
		lines[i] = fmt.Sprintf(format, i+1, line)
	}
	return []byte(strings.Join(lines, "\n"))
}

func TestSource_DefaultRegoVersion(t *testing.T) {
	tests := []struct {
		note         string
		module       string
		expFormatted string
		expErrs      []string
	}{
		{
			note: "v0", // from default rego-version
			module: `package test

p[x]            {
	x = "a"
}`,

			expErrs: []string{
				"test.rego:3: rego_parse_error: `if` keyword is required before rule body",
				"test.rego:3: rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note: "v1",
			module: `package test

p    contains    x    if      {
	x = "a"
}`,
			expFormatted: `package test

p contains x if {
	x = "a"
}
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			formatted, err := Source("test.rego", []byte(tc.module))
			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatal("expected errors but got nil")
				}

				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("expected error:\n\n%q\n\nbut got:\n\n%q", expErr, err)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				formattedStr := string(formatted)
				if formattedStr != tc.expFormatted {
					t.Fatalf("expected %q but got %q", tc.expFormatted, formattedStr)
				}
			}
		})
	}
}

func TestSourceWithOpts_DefaultRegoVersion(t *testing.T) {
	tests := []struct {
		note          string
		toRegoVersion ast.RegoVersion
		module        string
		expFormatted  string
		expErrs       []string
	}{
		{
			note:          "v0 -> v0", // from default rego-version
			toRegoVersion: ast.RegoV0,
			module: `package test

p[x]            {
	x = "a"
}`,
			expErrs: []string{
				"test.rego:3: rego_parse_error: `if` keyword is required before rule body",
				"test.rego:3: rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note:          "v0 -> v1", // from default rego-version
			toRegoVersion: ast.RegoV1,
			module: `package test

p[x]            {
	x = "a"
}`,
			expErrs: []string{
				"test.rego:3: rego_parse_error: `if` keyword is required before rule body",
				"test.rego:3: rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note:          "v1 -> v1", // from non-default rego-version
			toRegoVersion: ast.RegoV1,
			module: `package test

p    contains    x    if      {
	x = "a"
}`,
			expFormatted: `package test

p contains x if {
	x = "a"
}
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			formatted, err := SourceWithOpts("test.rego", []byte(tc.module), Opts{RegoVersion: tc.toRegoVersion})
			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatal("expected errors but got nil")
				}

				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("expected error:\n\n%q\n\nbut got:\n\n%q", expErr, err)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				formattedStr := string(formatted)
				if formattedStr != tc.expFormatted {
					t.Fatalf("expected %q but got %q", tc.expFormatted, formattedStr)
				}
			}
		})
	}
}

func TestGroupableOneLinerRules(t *testing.T) {
	contents := []byte(`package test

foo := 1 if input.x
foo := 2 if not input.x

a := 1
b := 2

c := 3

d := 4

# comment above group
e := 5
f := 6
`)

	formatted, err := Source("test.rego", contents)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !bytes.Equal(formatted, contents) {
		t.Fatalf("expected %q but got %q", formatted, contents)
	}
}

func TestFormatKeywordsInRefs(t *testing.T) {
	// No v2 entry: the rego_v2 feature implies keywords_in_refs, so a v2 target can't disable it.
	regoVersions := map[string]ast.RegoVersion{
		"v0": ast.RegoV0,
		"v1": ast.RegoV1,
	}

	for versionName, regoVersion := range regoVersions {
		t.Run(versionName, func(t *testing.T) {
			regoFiles, err := filepath.Glob(fmt.Sprintf("testfiles/%s/*.rego.formatted_no_keywords_in_refs", versionName))
			if err != nil {
				panic(err)
			}

			for _, expected_rego := range regoFiles {
				original_rego := strings.TrimSuffix(expected_rego, ".formatted_no_keywords_in_refs")
				t.Run(original_rego, func(t *testing.T) {
					expected, err := os.ReadFile(expected_rego)
					if err != nil {
						t.Fatalf("Failed to read expected rego source: %v", err)
					}

					original, err := os.ReadFile(original_rego)
					if err != nil {
						t.Fatalf("Failed to read rego source: %v", err)
					}

					caps := ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(regoVersion))
					feats := make([]string, 0, len(caps.Features))
					for _, f := range caps.Features {
						if f != ast.FeatureKeywordsInRefs {
							feats = append(feats, f)
						}
					}
					caps.Features = feats

					popts := ast.ParserOptions{
						RegoVersion: regoVersion,
						// The source is parsed with keywords in refs allowed; it is
						// only the formatting of refs that drops the feature.
						Capabilities: ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(regoVersion)),
					}
					opts := Opts{
						RegoVersion:   regoVersion,
						ParserOptions: &popts,
						Capabilities:  caps,
					}

					formatted, err := SourceWithOpts(original_rego, original, opts)
					if err != nil {
						t.Fatalf("Failed to format file: %v", err)
					}

					if ln, at := differsAt(formatted, expected); ln != 0 {
						t.Fatalf("Expected formatted bytes to equal expected bytes but differed near line %d / byte %d (got: %q, expected: %q):\n%s", ln, at, formatted[at], expected[at], prefixWithLineNumbers(formatted))
					}

					if _, err := ast.ParseModuleWithOpts(original_rego+".tmp", string(formatted), popts); err != nil {
						t.Fatalf("Failed to parse formatted bytes: %v", err)
					}

					formatted, err = SourceWithOpts(original_rego, formatted, opts)
					if err != nil {
						t.Fatal("Failed to double format file")
					}

					if ln, at := differsAt(formatted, expected); ln != 0 {
						t.Fatalf("Expected roundtripped bytes to equal expected bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
					}

				})
			}
		})
	}
}

func TestFormatKeywordsInRefsImpliedByRegoV2(t *testing.T) {
	v1v2, err := ast.NewRegoVersionSpan(ast.RegoV1, ast.RegoV2)
	if err != nil {
		t.Fatal(err)
	}
	v2v2 := ast.RegoVersionSpanOf(ast.RegoV2)

	without := func(v ast.RegoVersion, feature string) *ast.Capabilities {
		caps := ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(v))
		caps.Features = slices.DeleteFunc(caps.Features, func(f string) bool { return f == feature })
		return caps
	}

	const src = `package test
					p if input.and`

	tests := []struct {
		note string
		span ast.RegoVersionSpan
		caps *ast.Capabilities
		exp  string
	}{
		{
			note: "[v2, v2], keywords_in_refs",
			span: v2v2,
			caps: ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(ast.RegoV2)),
			exp: `package test

p if input.and
`,
		},
		{
			note: "[v2, v2], no keywords_in_refs",
			span: v2v2,
			caps: without(ast.RegoV2, ast.FeatureKeywordsInRefs),
			exp: `package test

p if input.and
`,
		},
		{
			note: "[v1, v2], keywords_in_refs",
			span: v1v2,
			caps: ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(ast.RegoV1)),
			exp: `package test

import rego.v2

p if input.and
`,
		},
		{
			// The output must stay readable at the v1 baseline, where rego_v2 doesn't imply the feature.
			note: "[v1, v2], no keywords_in_refs",
			span: v1v2,
			caps: without(ast.RegoV1, ast.FeatureKeywordsInRefs),
			exp: `package test

import rego.v2

p if input["and"]
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			formatted, err := SourceWithOpts("test.rego", []byte(src), Opts{
				RegoVersionSpan: tc.span,
				ParserOptions:   &ast.ParserOptions{RegoVersion: ast.RegoV2},
				Capabilities:    tc.caps,
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(formatted) != tc.exp {
				t.Fatalf("expected:\n%s\ngot:\n%s", tc.exp, formatted)
			}
		})
	}
}

// Regression test for #8557
func TestSingleItemHonorMultiline(t *testing.T) {
	contents := `package test

x0 := {{"foo", "bar"}}

x1 := {{
	"foo",
	"bar",
}}

x2 := {
	{
		"foo",
		"bar",
	},
}

x3 := {"foo": {
	"bar": "baz",
}}
`
	module := ast.MustParseModuleWithOpts(contents, ast.ParserOptions{RegoVersion: ast.RegoV1})
	formatted := string(MustAstWithOpts(module, Opts{RegoVersion: ast.RegoV1}))

	if contents != formatted {
		t.Fatalf("expected \n%sgot\n%s", contents, formatted)
	}
}

func TestFormatFailFastFormattedSource(t *testing.T) {
	cases := []struct {
		dir  string
		opts Opts
	}{
		{
			dir: "testfiles/v0",
			opts: Opts{
				RegoVersion:   ast.RegoV0,
				ParserOptions: &ast.ParserOptions{RegoVersion: ast.RegoV0},
				FailFast:      true,
			},
		},
		{
			dir: "testfiles/v1",
			opts: Opts{
				RegoVersion:   ast.RegoV1,
				ParserOptions: &ast.ParserOptions{RegoVersion: ast.RegoV1},
				FailFast:      true,
			},
		},
		{
			dir: "testfiles/v0_to_v1",
			opts: Opts{
				RegoVersion: ast.RegoV0CompatV1,
				FailFast:    true,
			},
		},
	}

	for _, tc := range cases {
		regoFiles, err := filepath.Glob(tc.dir + "/*.rego.formatted")
		if err != nil {
			panic(err)
		}

		if len(regoFiles) == 0 {
			t.Fatalf("Found no formatted files in %s", tc.dir)
		}

		for _, rego := range regoFiles {
			t.Run(rego, func(t *testing.T) {
				contents, err := os.ReadFile(rego)
				if err != nil {
					t.Fatalf("Failed to read rego source: %v", err)
				}

				formatted, err := SourceWithOpts(rego, contents, tc.opts)
				if err != nil {
					t.Fatalf("Expected formatted source to format without error, got: %v", err)
				}

				if ln, at := differsAt(formatted, contents); ln != 0 {
					t.Fatalf("Expected formatted bytes to equal source bytes but differed near line %d / byte %d:\n%s", ln, at, prefixWithLineNumbers(formatted))
				}
			})
		}
	}
}

func TestFormatFailFastLocation(t *testing.T) {
	cases := []struct {
		note   string
		module string
		expRow int
	}{
		{
			note: "formatted",
			module: `package p

import data.foo

allow if input.x

deny if input.y
`,
		},
		{
			note: "unformatted package",
			module: `package  p

allow if input.x
`,
			expRow: 1,
		},
		{
			note: "unformatted import",
			module: `package p

import  data.foo

allow if input.x
`,
			expRow: 3,
		},
		{
			note: "unformatted first rule",
			module: `package p

allow if  input.x

deny if  input.y
`,
			expRow: 3,
		},
		{
			note: "unformatted second rule",
			module: `package p

allow if input.x

deny if  input.y
`,
			expRow: 5,
		},
	}

	opts := Opts{
		RegoVersion:   ast.RegoV1,
		ParserOptions: &ast.ParserOptions{RegoVersion: ast.RegoV1},
		FailFast:      true,
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			formatted, err := SourceWithOpts("test.rego", []byte(tc.module), opts)

			if tc.expRow == 0 {
				if err != nil {
					t.Fatalf("Expected no error, got: %v", err)
				}
				if string(formatted) != tc.module {
					t.Fatalf("Expected:\n%s\n\nGot:\n%s", tc.module, formatted)
				}

				return
			}

			unformatted, ok := errors.AsType[UnformattedError](err)
			if !ok {
				t.Fatalf("Expected UnformattedError, got: %v", err)
			}
			if unformatted.Loc.Row != tc.expRow {
				t.Fatalf("Expected difference reported at row %d, got %d", tc.expRow, unformatted.Loc.Row)
			}
			if formatted != nil {
				t.Fatalf("Expected no formatted bytes, got:\n%s", formatted)
			}
		})
	}
}

func TestFormatFailFastReportsFormatErrors(t *testing.T) {
	cases := []struct {
		note           string
		module         string
		expErrs        []string
		expUnformatted bool
	}{
		{
			note: "arity error",
			module: `package p

r if {
	x := count(plus(1, 2, 3))
}
`,
			expErrs: []string{"plus: arity mismatch"},
		},
		{
			note: "arity errors in two rules",
			module: `package p

r if {
	x := count(plus(1, 2, 3))
}

q   :=   1

s if {
	x := count(minus(1, 2, 3))
}
`,
			expErrs: []string{"plus: arity mismatch", "minus: arity mismatch"},
		},
		{
			note: "difference before the arity error",
			module: `package p

q   :=   1

r if {
	x := count(plus(1, 2, 3))
}
`,
			expUnformatted: true,
		},
	}

	opts := Opts{
		RegoVersion:   ast.RegoV1,
		ParserOptions: &ast.ParserOptions{RegoVersion: ast.RegoV1},
		FailFast:      true,
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			_, err := SourceWithOpts("test.rego", []byte(tc.module), opts)

			if _, ok := errors.AsType[UnformattedError](err); ok != tc.expUnformatted {
				t.Fatalf("Expected UnformattedError: %t, got: %v", tc.expUnformatted, err)
			}

			if len(tc.expErrs) == 0 {
				return
			}
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d error", len(tc.expErrs))) {
				t.Fatalf("Expected %d errors, got: %v", len(tc.expErrs), err)
			}
			for _, exp := range tc.expErrs {
				if !strings.Contains(err.Error(), exp) {
					t.Errorf("Expected error to contain %q, got: %v", exp, err)
				}
			}
		})
	}
}

// 3064960 ns/op	 4573131 B/op	   26266 allocs/op // no optimizations
// 1737719 ns/op	 1972193 B/op	   14160 allocs/op // pre-allocate partitionComments
// 1674343 ns/op	 1916700 B/op	   11556 allocs/op // static memberRef & memberWithKeyRef
// 1594546 ns/op	 1882652 B/op	   10644 allocs/op // various minor fixes
// _853508 ns/op	  441730 B/op	    8895 allocs/op // partitionComments early return if unchanged
// _812859 ns/op	  362651 B/op	    8811 allocs/op // partitionComments reuse backing array
// _676179 ns/op	  995204 B/op	    8850 allocs/op // regression in 0fb7526
// _513570 ns/op	  378787 B/op	    8775 allocs/op // addressed regression with sync.Pool
// _481681 ns/op	  352130 B/op	    7954 allocs/op // new util.NewSlicePool using only pointers
// _365116 ns/op	  160528 B/op	    2098 allocs/op // new SkipDefensiveCopying option
func BenchmarkFormatLargePolicy(b *testing.B) {
	contents, err := os.ReadFile("testdata/bench.rego")
	if err != nil {
		b.Fatalf("Failed to read rego source: %v", err)
	}
	module := ast.MustParseModule(string(contents))
	opts := Opts{RegoVersion: ast.RegoV1, SkipDefensiveCopying: true}

	for b.Loop() {
		if _, err := AstWithOpts(module, opts); err != nil {
			b.Fatal(err)
		}
	}
}

// Each rule carries METADATA comments, so a module of n rules has 4n comments.
func BenchmarkFormatCommentedRules(b *testing.B) {
	for _, n := range []int{1000, 5000, 10000} {
		var sb strings.Builder
		sb.WriteString("package p\n")
		for i := range n {
			fmt.Fprintf(&sb, "\n# METADATA\n# labels:\n#   id: \"rule-%d\"\n#   version: \"1\"\n"+
				"allow if {\n\tinput.account == \"account-%d\"\n\tstartswith(input.resource, \"store:%d:\")\n}\n", i, i, i%10)
		}
		module := ast.MustParseModuleWithOpts(sb.String(), ast.ParserOptions{ProcessAnnotation: true})
		opts := Opts{RegoVersion: ast.RegoV1, SkipDefensiveCopying: true}

		b.Run(fmt.Sprintf("rules=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := AstWithOpts(module, opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Parsing always runs in full, before any layout, and it is the bulk of the cost below: roughly 30k
// of these allocs. BenchmarkFormatLargePolicy lays out the same module pre-parsed for 3188 allocs,
// so the layout is all FailFast can skip, and the savings on the last row are the layout it skipped.
//
// formatted/fail_fast=false  	3156799 ns/op	 2038109 B/op	   33208 allocs/op
// formatted/fail_fast=true   	3183775 ns/op	 2038132 B/op	   33209 allocs/op // no overhead beyond noise
// unformatted/fail_fast=false	3163590 ns/op	 2038238 B/op	   33209 allocs/op
// unformatted/fail_fast=true 	2546876 ns/op	 1795916 B/op	   30340 allocs/op // layout stops at the package
func BenchmarkFormatLargePolicySource(b *testing.B) {
	contents, err := os.ReadFile("testdata/bench.rego")
	if err != nil {
		b.Fatalf("Failed to read rego source: %v", err)
	}

	cases := []struct {
		note string
		src  []byte
	}{
		{
			note: "formatted",
			src:  contents,
		},
		{
			note: "unformatted",
			src:  bytes.Replace(contents, []byte("package regal.ast"), []byte("package  regal.ast"), 1),
		},
	}

	for _, tc := range cases {
		for _, failFast := range []bool{false, true} {
			opts := Opts{RegoVersion: ast.RegoV1, SkipDefensiveCopying: true, FailFast: failFast}

			b.Run(fmt.Sprintf("%s/fail_fast=%v", tc.note, failFast), func(b *testing.B) {
				for b.Loop() {
					if _, err := SourceWithOpts("bench.rego", tc.src, opts); err != nil {
						if _, ok := errors.AsType[UnformattedError](err); !ok {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func TestFormatComprehensionTermWithInfixCall(t *testing.T) {
	cases := []struct {
		note   string
		policy string
		want   string
	}{
		{
			note:   "array comprehension",
			policy: "r := [plus(x, 1) | x := [1, 2, 3][_]]\n",
			want:   "r := [(x + 1) | x := [1, 2, 3][_]]\n",
		},
		{
			note:   "set comprehension",
			policy: "r := {mul(x, 2) | x := [1, 2, 3][_]}\n",
			want:   "r := {(x * 2) | x := [1, 2, 3][_]}\n",
		},
		{
			note:   "object comprehension key",
			policy: "r := {minus(x, 1): x | x := [1, 2, 3][_]}\n",
			want:   "r := {(x - 1): x | x := [1, 2, 3][_]}\n",
		},
		{
			note:   "object comprehension value",
			policy: "r := {x: rem(x, 2) | x := [1, 2, 3][_]}\n",
			want:   "r := {x: (x % 2) | x := [1, 2, 3][_]}\n",
		},
		{
			note:   "comparison",
			policy: "r := [equal(x, 1) | x := [1, 2, 3][_]]\n",
			want:   "r := [(x == 1) | x := [1, 2, 3][_]]\n",
		},
		{
			note:   "parens in source are kept",
			policy: "r := [(x + 1) | x := [1, 2, 3][_]]\n",
			want:   "r := [(x + 1) | x := [1, 2, 3][_]]\n",
		},
		{
			note:   "non-infix call is left alone",
			policy: "r := [abs(x) | x := [1, 2, 3][_]]\n",
			want:   "r := [abs(x) | x := [1, 2, 3][_]]\n",
		},
		{
			note:   "infix call in body is left alone",
			policy: "r := [y | x := [1, 2, 3][_]; y := x + 1]\n",
			want:   "r := [y | x := [1, 2, 3][_]; y := x + 1]\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			formatted, err := SourceWithOpts("p.rego", []byte("package p\n\n"+tc.policy), Opts{RegoVersion: ast.RegoV1})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := string(formatted), "package p\n\n"+tc.want; got != want {
				t.Fatalf("expected:\n%s\ngot:\n%s", want, got)
			}
		})
	}
}

func TestFormatChainedRuleWithComments(t *testing.T) {
	cases := []struct {
		note          string
		parseVersion  ast.RegoVersion
		formatVersion ast.RegoVersion
		src           string
		want          string
	}{
		{
			note:          "object in contains head",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "object in contains head with assignment in second body",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	msg := input.a
} {
	# second case
	msg := input.b
}
`,
			want: `package example

violation contains {"msg": msg} if {
	msg := input.a
}

violation contains {"msg": msg} if {
	# second case
	msg := input.b
}
`,
		},
		{
			note:          "v0 to v1 conversion",
			parseVersion:  ast.RegoV0,
			formatVersion: ast.RegoV0CompatV1,
			src: `package example

violation[{"msg": msg}] {
	msg := input.a
} {
	# second case
	msg := input.b
}
`,
			want: `package example

import rego.v1

violation contains {"msg": msg} if {
	msg := input.a
}

violation contains {"msg": msg} if {
	# second case
	msg := input.b
}
`,
		},
		{
			note:          "v0 formatting",
			parseVersion:  ast.RegoV0,
			formatVersion: ast.RegoV0,
			src: `package example

violation[{"msg": msg}] {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

violation[{"msg": msg}] {
	input.a[msg]
}

violation[{"msg": msg}] {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "set in contains head",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

violation contains {msg} if {
	input.a[msg]
}

violation contains {msg} if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "object in rule value",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

p := {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

p := {"msg": msg} if {
	input.a[msg]
}

p := {"msg": msg} if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "object in partial object value",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

p[k] := {"msg": msg} if {
	input.a[k] == msg
} {
	# second case
	input.b[k] == msg
}
`,
			want: `package example

p[k] := {"msg": msg} if {
	input.a[k] == msg
}

p[k] := {"msg": msg} if {
	# second case
	input.b[k] == msg
}
`,
		},
		{
			note:          "object in function arg",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

f({"msg": msg}) := msg if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

f({"msg": msg}) := msg if {
	input.a[msg]
}

f({"msg": msg}) := msg if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "comment on chained brace line and inside body",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} { # on chain
	# second case
	input.b[msg]
}
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if { # on chain
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "comment between expressions in chained body",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	input.b[msg]
	# between expressions
	msg != ""
}
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if {
	input.b[msg]

	# between expressions
	msg != ""
}
`,
		},
		{
			note:          "inline comment on expression in chained body",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	input.b[msg] # inline in body
}
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if {
	input.b[msg] # inline in body
}
`,
		},
		{
			note:          "multiline object in head with comment in chained body",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {
	"a": msg,
	"b": 1,
} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
`,
			want: `package example

violation contains {
	"a": msg,
	"b": 1,
} if {
	input.a[msg]
}

violation contains {"a": msg, "b": 1} if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "three chained bodies with comments",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
} {
	# third case
	input.c[msg]
}
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if {
	# second case
	input.b[msg]
}

violation contains {"msg": msg} if {
	# third case
	input.c[msg]
}
`,
		},
		{
			note:          "inline chained body with trailing comment",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} { input.b[msg] } # inline
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if input.b[msg] # inline
`,
		},
		{
			note:          "template string in head with comment on chained brace line",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

p := $"{x}" if {
	x := input.a
} { # on chain
	x := input.b
}
`,
			want: `package example

p := $"{x}" if {
	x := input.a
}

p := $"{x}" if { # on chain
	x := input.b
}
`,
		},
		{
			note:          "multiline template string in head with comment on chained brace line",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src:           "package example\n\np := $`hello\n{x}` if {\n\tx := input.a\n} { # on chain\n\tx := input.b\n}\n",
			want:          "package example\n\np := $`hello\n{x}` if {\n\tx := input.a\n}\n\np := $`hello\n{x}` if { # on chain\n\tx := input.b\n}\n",
		},
		{
			note:          "multiline chained body with closing brace on expression line",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg] }
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if {
	# second case
	input.b[msg]
}
`,
		},
		{
			note:          "multiline chained body with comment on brace line and closing brace on expression line",
			parseVersion:  ast.RegoV1,
			formatVersion: ast.RegoV1,
			src: `package example

violation contains {"msg": msg} if {
	input.a[msg]
} { # on chain
	input.b[msg] } # after
`,
			want: `package example

violation contains {"msg": msg} if {
	input.a[msg]
}

violation contains {"msg": msg} if { # on chain
	input.b[msg] # after
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			popts := ast.ParserOptions{RegoVersion: tc.parseVersion}
			opts := Opts{
				RegoVersion:   tc.formatVersion,
				ParserOptions: &popts,
			}

			formatted, err := SourceWithOpts("policy.rego", []byte(tc.src), opts)
			if err != nil {
				t.Fatalf("format failed: %v", err)
			}
			if string(formatted) != tc.want {
				t.Fatalf("unexpected formatted output:\nwant:\n%s\ngot:\n%s", tc.want, formatted)
			}

			reparsed, err := ast.ParseModuleWithOpts("formatted.rego", string(formatted), ast.ParserOptions{RegoVersion: tc.formatVersion})
			if err != nil {
				t.Fatalf("formatted policy does not parse: %v\n%s", err, formatted)
			}
			if tc.parseVersion == tc.formatVersion {
				original := ast.MustParseModuleWithOpts(tc.src, popts)
				if !original.Equal(reparsed) {
					t.Fatalf("formatting changed the AST:\noriginal:\n%v\nreparsed:\n%v", original, reparsed)
				}
			}

			reformatOpts := Opts{RegoVersion: tc.formatVersion}
			if tc.formatVersion == ast.RegoV0 {
				reformatOpts.ParserOptions = &ast.ParserOptions{RegoVersion: ast.RegoV0}
			}
			again, err := SourceWithOpts("policy.rego", formatted, reformatOpts)
			if err != nil {
				t.Fatalf("re-format failed: %v", err)
			}
			if !bytes.Equal(formatted, again) {
				t.Fatalf("formatting is not idempotent:\nfirst:\n%s\nsecond:\n%s", formatted, again)
			}
		})
	}
}
