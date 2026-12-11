// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package compile

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gobwas/glob"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/test/cases"
	"github.com/open-policy-agent/opa/v1/topdown"
	"github.com/open-policy-agent/opa/v1/util"
)

// TestRegoWithOptimization runs the evaluation test cases like TestRego, but
// against a bundle built with optimization enabled, to catch changes in the
// optimizer, e.g. PE or copy-propagation, that alter policy semantics.
//
// The entrypoints of the build are derived from the data references of the
// query. Cases that cannot be optimized this way, or where the optimized
// bundle is not expected to behave the same, are listed in
// testdata/optimization_exceptions.yaml with the reason.
func TestRegoWithOptimization(t *testing.T) {
	t.Parallel()

	regoVersions := []struct {
		name    string
		version ast.RegoVersion
		dir     string
	}{
		{"v0", ast.RegoV0, "../test/cases/testdata/v0"},
		{"v1", ast.RegoV1, "../test/cases/testdata/v1"},
	}

	for _, level := range []int{1, 2} {
		t.Run(fmt.Sprintf("O%d", level), func(t *testing.T) {
			t.Parallel()

			for _, v := range regoVersions {
				t.Run(v.name, func(t *testing.T) {
					t.Parallel()

					for _, tc := range cases.MustLoad(v.dir).Sorted().Cases {
						t.Run(tc.Note, func(t *testing.T) {
							t.Parallel()

							if reason, ok := skipReason(tc.Note, level); ok {
								t.Skip(reason)
							}
							testRunOptimized(t, tc, v.version, level)
						})
					}
				})
			}
		})
	}
}

const optimizationExceptionsFile = "testdata/optimization_exceptions.yaml"

type optimizationException struct {
	glob   *glob.Pattern
	reason string
}

// optimizationExceptions loads the exceptions file: the cases not run with
// optimization enabled, and the reason.
var optimizationExceptions = sync.OnceValue(func() []optimizationException {
	bs, err := os.ReadFile(optimizationExceptionsFile)
	if err != nil {
		panic(err)
	}

	var raw map[string]string
	if err := util.Unmarshal(bs, &raw); err != nil {
		panic(fmt.Errorf("%s: %w", optimizationExceptionsFile, err))
	}

	var result []optimizationException
	for _, name := range util.KeysSorted(raw) {
		g, err := glob.Compile(name, '/')
		if err != nil {
			panic(fmt.Errorf("%s: invalid pattern %q: %w", optimizationExceptionsFile, name, err))
		}
		result = append(result, optimizationException{glob: g, reason: raw[name]})
	}
	return result
})

// skipReason returns the reason the case is not run at the level.
func skipReason(note string, level int) (string, bool) {
	for _, e := range optimizationExceptions() {
		if e.glob.Match(note) || e.glob.Match(fmt.Sprintf("O%d/%s", level, note)) {
			return e.reason, true
		}
	}
	return "", false
}

func testRunOptimized(t *testing.T, tc cases.TestCase, version ast.RegoVersion, level int) {
	t.Helper()

	// A panic would take down the whole run: report it as a failure of the case.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()

	if len(tc.Env) > 0 {
		t.Skip("case depends on environment variables")
	}
	if tc.StrictError {
		t.Skip("strict builtin errors are not preserved by the optimizer, which evaluates builtin errors as undefined")
	}
	if tc.ExperimentalKeywords {
		t.Skip("case uses experimental keywords")
	}

	popts := ast.ParserOptions{RegoVersion: version}

	query, err := ast.ParseBodyWithOpts(tc.Query, popts)
	if err != nil {
		t.Fatal(err)
	}

	b := &bundle.Bundle{
		Manifest: bundle.Manifest{Roots: &[]string{""}},
		Data:     map[string]any{},
	}
	b.Manifest.SetRegoVersion(version)
	if tc.Data != nil {
		b.Data = *tc.Data
	}

	parsed := make(map[string]*ast.Module, len(tc.Modules))
	for i, module := range tc.Modules {
		name := fmt.Sprintf("test-%d.rego", i)
		m, err := ast.ParseModuleWithOpts(name, module, popts)
		if err != nil {
			t.Fatal(err)
		}
		parsed[name] = m
		b.Modules = append(b.Modules, bundle.ModuleFile{
			URL:    name,
			Path:   name,
			Raw:    []byte(module),
			Parsed: m,
		})
	}

	// The compiler works on copies of the modules, which are left as parsed for
	// the bundle.
	compiler := ast.NewCompiler().WithDefaultRegoVersion(version)
	compiler.Compile(parsed)
	if compiler.Failed() {
		t.Fatal(compiler.Errors)
	}

	entrypoints := entrypointsOf(compiler, query)
	if len(entrypoints) == 0 {
		t.Skip("query does not refer to a rule to use as entrypoint")
	}

	c := New().
		WithBundle(b).
		WithRegoVersion(version).
		WithOptimizationLevel(level).
		WithEntrypoints(entrypoints...)
	if err := c.Build(t.Context()); err != nil {
		// The optimizer evaluates the policy, so an error the case expects at
		// query time can surface during the build instead.
		if tc.WantError != nil || tc.WantErrorCode != nil {
			assertWantedError(t, tc, err)
			return
		}
		// An entrypoint that is undefined for all inputs can't be optimized.
		if strings.Contains(err.Error(), "undefined entrypoint") && tc.WantResult != nil && len(*tc.WantResult) == 0 {
			return
		}
		t.Fatalf("optimization failed: %v", err)
	}

	optimized := c.Bundle()
	if optimized.Data == nil {
		optimized.Data = map[string]any{}
	}

	opts := []func(*rego.Rego){
		rego.Query(tc.Query),
		rego.ParsedBundle("optimized", optimized),
		rego.SetRegoVersion(version),
		rego.StrictBuiltinErrors(tc.StrictError),
	}
	switch {
	case tc.InputTerm != nil:
		opts = append(opts, rego.ParsedInput(ast.MustParseTerm(*tc.InputTerm).Value))
	case tc.Input != nil:
		opts = append(opts, rego.Input(*tc.Input))
	}

	rs, err := rego.New(opts...).Eval(t.Context())

	if tc.WantError != nil || tc.WantErrorCode != nil {
		assertWantedError(t, tc, err)
	}
	if err != nil && tc.WantError == nil && tc.WantErrorCode == nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if tc.WantResult == nil {
		if tc.WantError == nil && tc.WantErrorCode == nil {
			t.Fatal("expected one of: 'want_result', 'want_error_code', or 'want_error'")
		}
		return
	}

	exp := ast.NewSet()
	for _, bindings := range *tc.WantResult {
		exp.Add(ast.NewTerm(ast.MustInterfaceToValue(bindings)))
	}

	got := ast.NewSet()
	for _, r := range rs {
		bindings := map[string]any{}
		for k, v := range r.Bindings {
			if tc.IgnoreGeneratedVars && strings.HasPrefix(k, "__localq") {
				continue
			}
			bindings[k] = v
		}
		got.Add(ast.NewTerm(ast.MustInterfaceToValue(bindings)))
	}

	if tc.SortBindings {
		exp, got = sortedBindings(exp), sortedBindings(got)
	}

	if exp.Compare(got) != 0 {
		t.Fatalf("unexpected query result:\nexp: %v\ngot: %v", exp, got)
	}
}

func assertWantedError(t *testing.T, tc cases.TestCase, err error) {
	t.Helper()

	if tc.WantError != nil && (err == nil || !strings.Contains(err.Error(), *tc.WantError)) {
		t.Fatalf("expected error containing %q, got: %v", *tc.WantError, err)
	}
	if tc.WantErrorCode != nil {
		if terr, ok := errors.AsType[*topdown.Error](err); !ok || terr.Code != *tc.WantErrorCode {
			t.Fatalf("expected error code %q, got: %v", *tc.WantErrorCode, err)
		}
	}
}

// sortedBindings returns a copy of s in which array values of the bindings are
// sorted, as arrays are used to represent sets in the cases that opt in.
func sortedBindings(s ast.Set) ast.Set {
	out := ast.NewSet()
	s.Foreach(func(t *ast.Term) {
		obj := ast.NewObject()
		t.Value.(ast.Object).Foreach(func(k, v *ast.Term) {
			if arr, ok := v.Value.(*ast.Array); ok {
				sorted := make([]*ast.Term, 0, arr.Len())
				arr.Foreach(func(t *ast.Term) { sorted = append(sorted, t) })
				slices.SortFunc(sorted, func(a, b *ast.Term) int { return a.Value.Compare(b.Value) })
				v = ast.NewTerm(ast.NewArray(sorted...))
			}
			obj.Insert(k, v)
		})
		out.Add(ast.NewTerm(obj))
	})
	return out
}

// entrypointsOf returns the entrypoints (slash separated paths) for the rules
// referred to by the query: for each data reference, the longest ground prefix
// that is the path of a package or a rule.
func entrypointsOf(compiler *ast.Compiler, query ast.Body) []string {
	seen := map[string]struct{}{}
	var result []string

	ast.WalkRefs(query, func(r ast.Ref) bool {
		if !r.HasPrefix(ast.DefaultRootRef) {
			return false
		}
		prefix := r.GroundPrefix()
		for n := len(prefix); n > 1; n-- {
			if rules := compiler.GetRulesExact(prefix[:n]); len(rules) > 0 {
				if len(rules[0].Head.Args) > 0 {
					continue // a function can't be an entrypoint
				}
			} else if n < 3 || len(compiler.GetRulesWithPrefix(prefix[:n])) == 0 {
				// Neither a rule nor a path with rules below it. The latter needs
				// two components below data, to create the support module.
				continue
			}
			parts := make([]string, 0, n-1)
			for _, t := range prefix[1:n] {
				s, ok := t.Value.(ast.String)
				if !ok {
					parts = nil
					break
				}
				parts = append(parts, string(s))
			}
			if parts == nil {
				break
			}
			path := strings.Join(parts, "/")
			if _, ok := seen[path]; !ok {
				seen[path] = struct{}{}
				result = append(result, path)
			}
			break
		}
		return false
	})

	return result
}
