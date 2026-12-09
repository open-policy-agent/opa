// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package tester_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/cover"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/open-policy-agent/opa/v1/tester"
	"github.com/open-policy-agent/opa/v1/topdown"
	"github.com/open-policy-agent/opa/v1/types"
	"github.com/open-policy-agent/opa/v1/util"
	"github.com/open-policy-agent/opa/v1/util/channel"
	"github.com/open-policy-agent/opa/v1/util/test"
)

func TestRun(t *testing.T) {
	testRun(t, testRunConfig{})
}

func TestRunBenchmark(t *testing.T) {
	if testing.Short() {
		t.Skip("too slow for testing.Short")
	}

	testRun(t, testRunConfig{bench: true})
}

func TestRunBenchmarkTestCases(t *testing.T) {
	if testing.Short() {
		t.Skip("too slow for testing.Short")
	}

	files := map[string]string{
		"/a_test.rego": `package foo

			cases := {"one": 1, "two": 2}

			test_cases[name] if {
				some name, n in cases
				n > 0
			}

			test_nested[x][y] if {
				some x in ["a", "b"]
				some y in [1]
			}

			test_cases_fail[name] if {
				some name, n in cases
				n > 1
			}

			test_cases_all_fail[name] if {
				some name, n in cases
				n > 2
			}`,
	}

	rs, _ := doTestRunWithTmpDir(t, test.TempDir(t, files), testRunConfig{bench: true})

	results := map[string]*tester.Result{}
	for _, r := range rs {
		results[r.Name] = r
	}

	// Each test case of a passing test is benchmarked on its own; the test itself is not.
	for name, cases := range map[string][][]string{
		"test_cases":  {{"one"}, {"two"}},
		"test_nested": {{"a", "1"}, {"b", "1"}},
	} {
		r := results[name]
		if r == nil || !r.Pass() {
			t.Fatalf("Expected %v to pass, got %v", name, r)
		}
		if r.BenchmarkResult != nil {
			t.Errorf("Expected no BenchmarkResult for %v itself, got %v", name, r.BenchmarkResult)
		}

		var got [][]string
		for caseName, sr := range r.SubResults.Iter {
			if len(sr.SubResults) > 0 {
				if sr.BenchmarkResult != nil {
					t.Errorf("Expected no BenchmarkResult for %v %v, got %v", name, caseName, sr.BenchmarkResult)
				}
				continue
			}
			if sr.BenchmarkResult == nil || sr.BenchmarkResult.N == 0 {
				t.Errorf("Expected a BenchmarkResult for %v %v, got %v", name, caseName, sr.BenchmarkResult)
			}
			got = append(got, caseName)
		}
		if fmt.Sprint(got) != fmt.Sprint(cases) {
			t.Errorf("Expected test cases %v for %v, got %v", cases, name, got)
		}
	}

	// A failing test is not benchmarked as a whole, and neither are its failing test
	// cases, but its other test cases are, as they would be if written as separate tests.
	r := results["test_cases_fail"]
	if r == nil || !r.Fail {
		t.Fatalf("Expected test_cases_fail to fail, got %v", r)
	}
	if r.BenchmarkResult != nil {
		t.Errorf("Expected no BenchmarkResult for test_cases_fail, got %v", r.BenchmarkResult)
	}
	one, two := r.SubResults["one"], r.SubResults["two"]
	if one == nil || two == nil || !one.Fail || two.Fail {
		t.Fatalf("Expected only test case one of test_cases_fail to fail, got %v", r.SubResults)
	}
	if one.BenchmarkResult != nil {
		t.Errorf("Expected no BenchmarkResult for test_cases_fail one, got %v", one.BenchmarkResult)
	}
	if two.BenchmarkResult == nil || two.BenchmarkResult.N == 0 {
		t.Errorf("Expected a BenchmarkResult for test_cases_fail two, got %v", two.BenchmarkResult)
	}

	r = results["test_cases_all_fail"]
	if r == nil || !r.Fail {
		t.Fatalf("Expected test_cases_all_fail to fail, got %v", r)
	}
	if r.BenchmarkResult != nil {
		t.Errorf("Expected no BenchmarkResult for test_cases_all_fail, got %v", r.BenchmarkResult)
	}
	for caseName, sr := range r.SubResults.Iter {
		if !sr.Fail || sr.BenchmarkResult != nil {
			t.Errorf("Expected test_cases_all_fail %v to fail without a BenchmarkResult, got %v with %v", caseName, sr, sr.BenchmarkResult)
		}
	}
}

func TestRunBenchmarkTestCasesTimeout(t *testing.T) {
	registerSleepBuiltin()

	files := map[string]string{
		"/a_test.rego": `package foo

		# Evaluating the test once takes about 2ms, which is within the timeout, but
		# the benchmark of each test case runs for about a second, so it times out.
		test_cases[name] if {
			some name in ["one", "two"]
			test.sleep("1ms")
		}`,
	}

	paths := []string{test.TempDir(t, files)}
	modules, store, err := tester.Load(paths, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetTimeout(200 * time.Millisecond).SetStore(store).SetModules(modules)

	ch, err := runner.RunBenchmarks(ctx, txn, tester.BenchmarkOptions{})
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	// The test case that times out first does not keep the other one from being benchmarked.
	results := channel.Collect(ch)
	if len(results) != 1 || !topdown.IsCancel(results[0].Error) {
		t.Fatalf("Expected one test with a cancel error, got %v", results)
	}
	for _, name := range []string{"one", "two"} {
		if sr := results[0].SubResults[name]; sr == nil || !sr.Fail || sr.BenchmarkResult != nil {
			t.Errorf("Expected test case %v to time out, got %v", name, sr)
		}
	}
}

func TestRunWithCoverage(t *testing.T) {
	cov := cover.New()
	modules := testRun(t, testRunConfig{coverTracer: cov})
	report := cov.Report(modules)
	if len(report.Files) != len(modules) {
		t.Errorf("Expected %d files in coverage report, got %d", len(modules), len(report.Files))
	}
	if report.Coverage == 0 {
		t.Error("Expected test coverage")
	}
}

type expectedTestResult struct {
	wantErr  bool
	wantFail bool
	wantSkip bool
	cases    map[string]expectedTestResult
}

type testRunConfig struct {
	bench          bool
	filter         string
	coverTracer    topdown.QueryTracer
	prefixMatchers []string
}

type expectedTestResults map[[2]string]expectedTestResult

func testRun(t *testing.T, conf testRunConfig) map[string]*ast.Module {
	files := map[string]string{
		"/a.rego": `package foo
			import rego.v1

			allow if { true }
			`,
		"/a_test.rego": `package foo
			import rego.v1

			test_pass if { allow }
			non_test if { true }
			test_fail if { not allow }
			test_fail_non_bool = 100
			test_err if { conflict }
			conflict = true
			conflict = false
			test_duplicate if { false }
			test_duplicate if { true }
			test_duplicate if { true }
			todo_test_skip if { true }
			`,
		"/b_test.rego": `package bar
			import rego.v1

			test_duplicate if { true }`,
		"/c_test.rego": `package baz
			import rego.v1

			a.b.test_duplicate if { false }
			a.b.test_duplicate if { true }
			a.b.test_duplicate if { true }`,
		// Regression test for issue #5496.
		"/d_test.rego": `package test
			import rego.v1

			a[0] := 1
			test_pass if { true }`,
		"/e_test.rego": `package qux
			import rego.v1

			test_cases_pass[x] if { some x in ["foo", "bar"] }
			test_cases_fail[x] if { some x in ["foo", "bar"]; false }
			test_cases_partial_fail[x] if { some x in ["foo", "bar", "baz"]; x != "bar" }
			test_cases_nested[x][y] if { some x in ["foo", "bar"]; some y in ["do", "re", "mi"]; not f(x, y) }
			f(x, y) if { x == "foo"; y == "re" }`,
	}

	tests := expectedTestResults{
		{"data.foo", "test_pass"}:                  {false, false, false, nil},
		{"data.foo", "test_fail"}:                  {false, true, false, nil},
		{"data.foo", "test_fail_non_bool"}:         {false, true, false, nil},
		{"data.foo", "test_duplicate"}:             {false, true, false, nil},
		{"data.foo", "test_duplicate#01"}:          {false, false, false, nil},
		{"data.foo", "test_duplicate#02"}:          {false, false, false, nil},
		{"data.foo", "test_err"}:                   {true, false, false, nil},
		{"data.foo", "todo_test_skip"}:             {false, false, true, nil},
		{"data.bar", "test_duplicate"}:             {false, false, false, nil},
		{"data.baz", "a.b.test_duplicate"}:         {false, true, false, nil},
		{"data.baz", "a.b[\"test_duplicate#01\"]"}: {false, false, false, nil},
		{"data.baz", "a.b[\"test_duplicate#02\"]"}: {false, false, false, nil},
		{"data.test", "test_pass"}:                 {false, false, false, nil},
		{"data.qux", "test_cases_pass"}: {false, false, false, map[string]expectedTestResult{
			"foo": {false, false, false, nil},
			"bar": {false, false, false, nil},
		}},
		{"data.qux", "test_cases_fail"}: {false, true, false, map[string]expectedTestResult{
			"foo": {false, true, false, nil},
			"bar": {false, true, false, nil},
		}},
		{"data.qux", "test_cases_partial_fail"}: {false, true, false, map[string]expectedTestResult{
			"foo": {false, false, false, nil},
			"bar": {false, true, false, nil},
			"baz": {false, false, false, nil},
		}},
		{"data.qux", "test_cases_nested"}: {false, true, false, map[string]expectedTestResult{
			"foo": {false, true, false, map[string]expectedTestResult{
				"do": {false, false, false, nil},
				"re": {false, true, false, nil},
				"mi": {false, false, false, nil},
			}},
			"bar": {false, false, false, map[string]expectedTestResult{
				"do": {false, false, false, nil},
				"re": {false, false, false, nil},
				"mi": {false, false, false, nil},
			}},
		}},
	}

	rs, modules := doTestRunWithTmpDir(t, test.TempDir(t, files), conf)
	validateTestResults(t, tests, rs, conf)

	return modules
}

func doTestRunWithTmpDir(t *testing.T, dir string, conf testRunConfig) ([]*tester.Result, map[string]*ast.Module) {
	t.Helper()

	modules, store, err := tester.Load([]string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	runner := tester.NewRunner().
		SetStore(store).
		SetModules(modules).
		Filter(conf.filter).
		SetTimeout(60 * time.Second).
		SetCoverageQueryTracer(conf.coverTracer).
		SetPrefixMatchers(util.Map(conf.prefixMatchers, ast.MustParseRef)...)

	var ch chan *tester.Result
	if conf.bench {
		ch, err = runner.RunBenchmarks(ctx, txn, tester.BenchmarkOptions{})
	} else {
		ch, err = runner.RunTests(ctx, txn)
	}
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	return channel.Collect(ch), modules
}

func validateTestResults(t *testing.T, tests expectedTestResults, rs []*tester.Result, conf testRunConfig) {
	t.Helper()
	seen := map[[2]string]struct{}{}
	for _, r := range rs {
		k := [2]string{r.Package, r.Name}
		seen[k] = struct{}{}
		exp, ok := tests[k]
		if !ok {
			t.Errorf("Unexpected result for %v", k)
			continue
		} else if exp.wantSkip != r.Skip || exp.wantErr != (r.Error != nil) || exp.wantFail != r.Fail {
			t.Errorf("Expected %+v for %v but got: %v", exp, k, r)
		} else {
			// Test passed
			// Test cases are benchmarked on their own (see TestRunBenchmarkTestCases).
			if conf.bench && r.BenchmarkResult == nil && len(r.SubResults) == 0 {
				t.Errorf("Expected BenchmarkResult for test %v, got nil", k)
			} else if !conf.bench && r.BenchmarkResult != nil {
				t.Errorf("Unexpected BenchmarkResult for test %v, expected nil", k)
			}
		}

		if exp.cases != nil {
			validateSubTestResults(t, exp.cases, r.SubResults)
		}
	}
	for k := range tests {
		if _, ok := seen[k]; !ok {
			t.Errorf("Expected result for %v", k)
		}
	}
}

func validateSubTestResults(t *testing.T, tests map[string]expectedTestResult, srs tester.SubResultMap) {
	t.Helper()
	seen := map[string]struct{}{}
	for k, exp := range tests {
		seen[k] = struct{}{}
		sr, ok := srs[k]
		if !ok {
			t.Errorf("Expected sub-result for %v", k)
			continue
		}

		if exp.wantFail != sr.Fail {
			t.Errorf("Expected %+v for %v but got: %v", exp, k, sr)
		}
	}
	for k, v := range srs {
		if _, ok := seen[k]; !ok {
			t.Errorf("Expected sub-result for %v", k)
		}

		if v.SubResults != nil {
			validateSubTestResults(t, tests[k].cases, v.SubResults)
		}
	}
}

func TestRunWithLogicalKeywords(t *testing.T) {
	files := map[string]string{
		"/policy.rego": `package logic
			import future.keywords.and
			import future.keywords.or

			allow if {
				input.user == "alice" or (input.role == "admin" and input.verified)
			}`,
		"/policy_test.rego": `package logic

			test_or_lhs if { allow with input as {"user": "alice"} }
			test_and if { allow with input as {"role": "admin", "verified": true} }
			test_and_rhs_false if { not allow with input as {"role": "admin", "verified": false} }
			test_fail if { allow with input as {"user": "bob"} }`,
		"/policy_test2.rego": `package logic
			import future.keywords.and
			import future.keywords.or

			test_keywords_in_test_body if { 
				true and true or false 
			}`,
	}

	tests := expectedTestResults{
		{"data.logic", "test_or_lhs"}:                {false, false, false, nil},
		{"data.logic", "test_and"}:                   {false, false, false, nil},
		{"data.logic", "test_and_rhs_false"}:         {false, false, false, nil},
		{"data.logic", "test_fail"}:                  {false, true, false, nil},
		{"data.logic", "test_keywords_in_test_body"}: {false, false, false, nil},
	}

	conf := testRunConfig{}
	rs, _ := doTestRunWithTmpDir(t, test.TempDir(t, files), conf)
	validateTestResults(t, tests, rs, conf)
}

func TestRunWithPrefixMatchers(t *testing.T) {
	files := map[string]string{
		"/a_b_c_test.rego": `package a.b.c_test

		test_input_1 if true
		test_input_2 if true

		nested.test_input_3 if true`,
	}

	cases := []struct {
		note     string
		prefixes []string
		tests    expectedTestResults
	}{
		{
			note:     "empty prefixes matches all tests",
			prefixes: nil,
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}:        {false, false, false, nil},
				{"data.a.b.c_test", "test_input_2"}:        {false, false, false, nil},
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "data document ref",
			prefixes: []string{"data"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}:        {false, false, false, nil},
				{"data.a.b.c_test", "test_input_2"}:        {false, false, false, nil},
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "package name",
			prefixes: []string{"data.a.b.c_test"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}:        {false, false, false, nil},
				{"data.a.b.c_test", "test_input_2"}:        {false, false, false, nil},
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "package prefix",
			prefixes: []string{"data.a.b"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}:        {false, false, false, nil},
				{"data.a.b.c_test", "test_input_2"}:        {false, false, false, nil},
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "exact ref match",
			prefixes: []string{"data.a.b.c_test.test_input_1"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}: {false, false, false, nil},
			},
		},
		{
			note:     "nested test",
			prefixes: []string{"data.a.b.c_test.nested.test_input_3"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "no tests match",
			prefixes: []string{"data.x.y.z"},
			tests:    nil,
		},
		{
			note:     "prefix longer than refs",
			prefixes: []string{"data.a.b.c_test.test_input_1.extra"},
			tests:    nil,
		},
		{
			note:     "multiple prefixes matches",
			prefixes: []string{"data.a.b.c_test.test_input_1", "data.a.b.c_test.nested"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}:        {false, false, false, nil},
				{"data.a.b.c_test", "nested.test_input_3"}: {false, false, false, nil},
			},
		},
		{
			note:     "multiple prefixes one match",
			prefixes: []string{"data.a.b.c_test.test_input_1", "data.x.y.z"},
			tests: expectedTestResults{
				{"data.a.b.c_test", "test_input_1"}: {false, false, false, nil},
			},
		},
		{
			note:     "multiple prefixes no match",
			prefixes: []string{"data.a.b.c_test.test_input_1.extra", "data.x.y.z"},
			tests:    nil,
		},
	}

	d := test.TempDir(t, files)
	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			conf := testRunConfig{prefixMatchers: tc.prefixes}
			rs, _ := doTestRunWithTmpDir(t, d, conf)
			validateTestResults(t, tc.tests, rs, conf)
		})
	}

}

func TestRunTestWithAndWithoutPrintCapture(t *testing.T) {
	paths := []string{test.TempDirOf(t, "/a_test.rego", `package print_test
		test_print if {
			x := 2 + 2
			print(x)
			x == 4
		}`),
	}
	modules, store, err := tester.Load(paths, nil)
	if err != nil {
		t.Fatal(err)
	}

	txn := storage.NewTransactionOrDie(t.Context(), store)
	defer store.Abort(t.Context(), txn)

	for capture, expected := range map[bool]string{true: "4\n", false: ""} {
		ch, err := tester.NewRunner().
			SetStore(store).
			SetModules(modules).
			CapturePrintOutput(capture).
			RunTests(t.Context(), txn)

		if err != nil {
			t.Fatal(err)
		}
		if result := <-ch; string(result.Output) != expected {
			t.Fatalf("Expected print output to be %q, got: %q", expected, result.Output)
		}
	}
}

func TestRunWithFilterRegex(t *testing.T) {
	files := map[string]string{
		"/a.rego": `package foo
			import rego.v1

			allow if { true }
			`,
		"/a_test.rego": `package foo
			import rego.v1

			test_pass if { allow }
			non_test if { true }
			test_fail if { not allow }
			test_fail_non_bool = 100
			test_err if { conflict }
			conflict = true
			conflict = false
			test_duplicate if { false }
			test_duplicate if { true }
			test_duplicate if { true }
			todo_test_skip if { true }
			todo_test_skip_too if { false }
			test_cases[x][y] if { x := "foo"; y := "bar" }
			test_duplicate.foo[y] if { x := "foo"; y := "bar" }
			test_duplicate[x][y] if { x := "foo"; y := "bar" }
			`,
		"/b_test.rego": `package bar
			import rego.v1

			test_duplicate if { true }`,
		"/c_test.rego": `package baz
			import rego.v1

			a.b.test_duplicate if { false }
			a.b.test_duplicate if { true }
			a.b.test_duplicate if { true }`,
	}

	cases := []struct {
		note  string
		regex string
		tests expectedTestResults
	}{
		{
			note:  "all tests match",
			regex: ".*",
			tests: expectedTestResults{
				{"data.foo", "test_pass"}:                  {false, false, false, nil},
				{"data.foo", "test_fail"}:                  {false, true, false, nil},
				{"data.foo", "test_fail_non_bool"}:         {false, true, false, nil},
				{"data.foo", "test_duplicate"}:             {false, true, false, nil},
				{"data.foo", "test_duplicate#01"}:          {false, false, false, nil},
				{"data.foo", "test_duplicate#02"}:          {false, false, false, nil},
				{"data.foo", "test_err"}:                   {true, false, false, nil},
				{"data.foo", "todo_test_skip"}:             {false, false, true, nil},
				{"data.foo", "todo_test_skip_too"}:         {false, false, true, nil},
				{"data.foo", "test_cases"}:                 {false, false, false, nil},
				{"data.foo", "test_duplicate#03"}:          {false, false, false, nil},
				{"data.foo", "test_duplicate#04"}:          {false, false, false, nil},
				{"data.bar", "test_duplicate"}:             {false, false, false, nil},
				{"data.baz", "a.b.test_duplicate"}:         {false, true, false, nil},
				{"data.baz", "a.b[\"test_duplicate#01\"]"}: {false, false, false, nil},
				{"data.baz", "a.b[\"test_duplicate#02\"]"}: {false, false, false, nil},
			},
		},
		{
			note:  "no filter",
			regex: "",
			tests: expectedTestResults{
				{"data.foo", "test_pass"}:                  {false, false, false, nil},
				{"data.foo", "test_fail"}:                  {false, true, false, nil},
				{"data.foo", "test_fail_non_bool"}:         {false, true, false, nil},
				{"data.foo", "test_duplicate"}:             {false, true, false, nil},
				{"data.foo", "test_duplicate#01"}:          {false, false, false, nil},
				{"data.foo", "test_duplicate#02"}:          {false, false, false, nil},
				{"data.foo", "test_err"}:                   {true, false, false, nil},
				{"data.foo", "todo_test_skip"}:             {false, false, true, nil},
				{"data.foo", "todo_test_skip_too"}:         {false, false, true, nil},
				{"data.foo", "test_cases"}:                 {false, false, false, nil},
				{"data.foo", "test_duplicate#03"}:          {false, false, false, nil},
				{"data.foo", "test_duplicate#04"}:          {false, false, false, nil},
				{"data.bar", "test_duplicate"}:             {false, false, false, nil},
				{"data.baz", "a.b.test_duplicate"}:         {false, true, false, nil},
				{"data.baz", "a.b[\"test_duplicate#01\"]"}: {false, false, false, nil},
				{"data.baz", "a.b[\"test_duplicate#02\"]"}: {false, false, false, nil},
			},
		},
		{
			note:  "no tests match",
			regex: "^$",
			tests: nil,
		},
		{
			note:  "single package name",
			regex: "bar",
			tests: expectedTestResults{
				{"data.bar", "test_duplicate"}: {false, false, false, nil},
			},
		},
		{
			note:  "single package explicit",
			regex: "data.bar.test_duplicate",
			tests: expectedTestResults{
				{"data.bar", "test_duplicate"}: {false, false, false, nil},
			},
		},
		{
			note:  "single test",
			regex: "test_pass",
			tests: expectedTestResults{
				{"data.foo", "test_pass"}: {false, false, false, nil},
			},
		},
		{
			note:  "single test explicit",
			regex: "data.foo.test_pass",
			tests: expectedTestResults{
				{"data.foo", "test_pass"}: {false, false, false, nil},
			},
		},
		{
			note:  "single test skipped explicit",
			regex: "data.foo.todo_test_skip_too",
			tests: expectedTestResults{
				{"data.foo", "todo_test_skip_too"}: {false, false, true, nil},
			},
		},
		{
			note:  "wildcards",
			regex: "^.*foo.*_fail.*$",
			tests: expectedTestResults{
				{"data.foo", "test_fail"}:          {false, true, false, nil},
				{"data.foo", "test_fail_non_bool"}: {false, true, false, nil},
			},
		},
		{
			note:  "mixed",
			regex: "(bar|data.foo.test_pass)",
			tests: expectedTestResults{
				{"data.foo", "test_pass"}:      {false, false, false, nil},
				{"data.bar", "test_duplicate"}: {false, false, false, nil},
			},
		},
		{
			note:  "case insensitive",
			regex: "(?i)DATA.BAR",
			tests: expectedTestResults{
				{"data.bar", "test_duplicate"}: {false, false, false, nil},
			},
		},
		{
			note:  "matching ref rule halfways",
			regex: "data.baz.a",
			tests: expectedTestResults{
				{"data.baz", "a.b.test_duplicate"}:         {false, true, false, nil},
				{"data.baz", "a.b[\"test_duplicate#01\"]"}: {false, false, false, nil},
				{"data.baz", "a.b[\"test_duplicate#02\"]"}: {false, false, false, nil},
			},
		},
		{
			note:  "matching sub-test rule",
			regex: "data.foo.test_cases",
			tests: expectedTestResults{
				{"data.foo", "test_cases"}: {false, false, false, nil},
			},
		},
	}

	d := test.TempDir(t, files)
	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			conf := testRunConfig{filter: tc.regex}
			rs, _ := doTestRunWithTmpDir(t, d, conf)
			validateTestResults(t, tc.tests, rs, conf)
		})
	}
}

func TestRunnerCancel(t *testing.T) {
	testCancel(t, false)
}

func TestRunnerCancelBenchmark(t *testing.T) {
	testCancel(t, true)
}

func testCancel(t *testing.T, bench bool) {
	registerSleepBuiltin()

	ctx, cancel := context.WithCancel(t.Context())

	module := `package foo
	import rego.v1

	test_1 if { test.sleep("100ms") }
	test_2 if { true }`

	paths := []string{test.TempDirOf(t, "/a_test.rego", module)}
	modules, store, err := tester.Load(paths, nil)
	if err != nil {
		t.Fatal(err)
	}

	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetStore(store).SetModules(modules)

	// Everything below uses a canceled context..
	cancel()

	var ch chan *tester.Result
	if bench {
		ch, err = runner.RunBenchmarks(ctx, txn, tester.BenchmarkOptions{})
	} else {
		ch, err = runner.RunTests(ctx, txn)
	}
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	results := channel.Collect(ch)
	if len(results) != 0 {
		t.Fatalf("Expected no tests to be run but, got: %d", len(results))
	}
}

func TestRunnerTimeout(t *testing.T) {
	test.Skip(t)
	testTimeout(t, false)
}

func TestRunnerTimeoutBenchmark(t *testing.T) {
	testTimeout(t, true)
}

func testTimeout(t *testing.T, bench bool) {
	registerSleepBuiltin()

	files := map[string]string{
		"/a_test.rego": `package foo
		import rego.v1

		test_1 if { test.sleep("100ms") }

		# 1ms is low enough for a single test to pass,
		# but long enough for benchmark to timeout
		test_2 if { test.sleep("1ms") }`,
	}

	paths := []string{test.TempDir(t, files)}
	modules, store, err := tester.Load(paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	duration, err := time.ParseDuration("15ms")
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetTimeout(duration).SetStore(store).SetModules(modules)

	var ch chan *tester.Result
	if bench {
		ch, err = runner.RunBenchmarks(ctx, txn, tester.BenchmarkOptions{})
	} else {
		ch, err = runner.RunTests(ctx, txn)
	}
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	results := channel.Collect(ch)
	if bench {
		if !topdown.IsCancel(results[1].Error) {
			t.Fatalf("Expected cancel error for second test but got: %v", results[1].Error)
		}
	} else {
		if !topdown.IsCancel(results[1].Error) {
			t.Fatal("Expected test to have timed out")
		}
	}
}

func TestRunnerStackTraces(t *testing.T) {
	files := map[string]string{
		"/test.rego": `package test

conflicting := 1

conflicting := 2

test_conflict if { conflicting }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	run := func(stackTraces bool) *topdown.Error {
		ctx := t.Context()
		txn := storage.NewTransactionOrDie(ctx, store)
		defer store.Abort(ctx, txn)

		ch, err := tester.NewRunner().
			SetStore(store).
			SetModules(modules).
			StackTraces(stackTraces).
			RunTests(ctx, txn)
		if err != nil {
			t.Fatal(err)
		}

		var results []*tester.Result
		for r := range ch {
			results = append(results, r)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d", len(results))
		}

		tdErr, ok := errors.AsType[*topdown.Error](results[0].Error)
		if !ok {
			t.Fatalf("expected *topdown.Error, got %v (%[1]T)", results[0].Error)
		}
		return tdErr
	}

	if trace := run(false).StackTrace; trace != nil {
		t.Fatal("expected no stack trace by default, got:", trace)
	}

	// Frames carry the temp dir the fixture was written to, so match suffixes.
	trace := run(true).StackTrace
	expected := []string{"test.rego:5: 2", "test.rego:7: conflicting", "1:1: data.test.test_conflict"}

	if len(trace) != len(expected) {
		t.Fatalf("expected %d frames, got %d: %v", len(expected), len(trace), trace)
	}
	for i, suffix := range expected {
		if frame := trace[i].String(); !strings.HasSuffix(frame, suffix) {
			t.Fatalf("frame %d: expected suffix %q, got %q", i, suffix, frame)
		}
	}
}

func TestRunnerStackTracesOnRaisedBuiltinErrors(t *testing.T) {
	files := map[string]string{
		"/test.rego": `package test

bad if { to_number("not a number") }

test_bad if { bad }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	ch, err := tester.NewRunner().
		SetStore(store).
		SetModules(modules).
		RaiseBuiltinErrors(true).
		StackTraces(true).
		RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	var results []*tester.Result
	for r := range ch {
		results = append(results, r)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}

	tdErr, ok := errors.AsType[*topdown.Error](results[0].Error)
	if !ok {
		t.Fatalf("expected *topdown.Error, got %v (%[1]T)", results[0].Error)
	}

	// Frames carry the temp dir the fixture was written to, so match suffixes.
	expected := []string{`test.rego:3: to_number("not a number")`, "test.rego:5: bad", "1:1: data.test.test_bad"}

	if len(tdErr.StackTrace) != len(expected) {
		t.Fatalf("expected %d frames, got %d: %v", len(expected), len(tdErr.StackTrace), tdErr.StackTrace)
	}
	for i, suffix := range expected {
		if frame := tdErr.StackTrace[i].String(); !strings.HasSuffix(frame, suffix) {
			t.Fatalf("frame %d: expected suffix %q, got %q", i, suffix, frame)
		}
	}
}

func TestRunnerPrintOutput(t *testing.T) {
	files := map[string]string{
		"/test.rego": `package test
		import rego.v1

		test_a if { print("A") }
		test_b if { false; print("B") }
		test_c if { print("C"); false }
		p.q.r.test_d if { print("D") }`,
		"/test2.rego": `package test
		import rego.v1

		test_d if { print("D") }
		test_e if { false; print("E") }
		test_f if { print("F"); false }
		p.q.r.test_g if { print("G") }`,
		"/test3.rego": `package test
		import rego.v1

		test_h if { print("H") }
		test_i if { false; print("I") }
		test_j if { print("J"); false }
		p.q.r.test_k if { print("K") }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetStore(store).SetModules(modules).CapturePrintOutput(true)
	ch, err := runner.RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	exp := map[string]map[string]string{
		"test.rego": {
			"test_a":       "A\n",
			"test_b":       "",
			"test_c":       "C\n",
			"p.q.r.test_d": "D\n",
		},
		"test2.rego": {
			"test_d":       "D\n",
			"test_e":       "",
			"test_f":       "F\n",
			"p.q.r.test_g": "G\n",
		},
		"test3.rego": {
			"test_h":       "H\n",
			"test_i":       "",
			"test_j":       "J\n",
			"p.q.r.test_k": "K\n",
		},
	}

	got := map[string]map[string]string{}
	for r := range ch {
		file := filepath.Base(r.Location.File)
		if got[file] == nil {
			got[file] = map[string]string{}
		}
		got[file][r.Name] = string(r.Output)
	}

	if !maps.Equal(exp["test.rego"], got["test.rego"]) {
		t.Fatal("test.rego expected:", exp["test.rego"], "got:", got["test.rego"])
	}
	if !maps.Equal(exp["test2.rego"], got["test2.rego"]) {
		t.Fatal("test2.rego expected:", exp["test2.rego"], "got:", got["test2.rego"])
	}
	if !maps.Equal(exp["test3.rego"], got["test3.rego"]) {
		t.Fatal("test3.rego expected:", exp["test3.rego"], "got:", got["test3.rego"])
	}
}

// TestRunnerPrintOutputWithCoverage guards against a regression where the
// supplementary (no-indexing / no-early-exit) coverage passes shared the
// baseline's print hook, duplicating each print() call's output.
func TestRunnerPrintOutputWithCoverage(t *testing.T) {
	files := map[string]string{
		"/test.rego": `package test

		test_a if { print("A") }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().
		SetStore(store).
		SetModules(modules).
		CapturePrintOutput(true).
		SetCoverageQueryTracer(cover.New())

	ch, err := runner.RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	for r := range ch {
		if r.Name != "test_a" {
			continue
		}
		if got := string(r.Output); got != "A\n" {
			t.Fatalf("expected print output %q, got %q (supplementary coverage passes may be duplicating it)", "A\n", got)
		}
	}
}

func TestRunnerWithCustomBuiltin(t *testing.T) {
	var myBuiltinDecl = &ast.Builtin{
		Name: "my_sum",
		Decl: types.NewFunction(
			types.Args(
				types.N,
				types.N,
			),
			types.N,
		),
	}

	var myBuiltin = &tester.Builtin{
		Decl: myBuiltinDecl,
		Func: rego.Function2(
			&rego.Function{
				Name: myBuiltinDecl.Name,
				Decl: myBuiltinDecl.Decl,
			},
			func(_ rego.BuiltinContext, a, b *ast.Term) (*ast.Term, error) {
				var num1, num2 int
				if err := ast.As(a.Value, &num1); err != nil {
					return nil, err
				}
				if err := ast.As(b.Value, &num2); err != nil {
					return nil, err
				}
				return ast.IntNumberTerm(num1 + num2), nil
			},
		),
	}

	files := map[string]string{
		"/test.rego": `package test
		import rego.v1

		test_a if { my_sum(2,3) == 5 }
		test_b if { my_sum(5,4) == 1 }
		test_c if { my_sum(4,1.0) == 5 }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetStore(store).SetModules(modules).AddCustomBuiltins([]*tester.Builtin{myBuiltin})
	ch, err := runner.RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	exp := map[string]bool{
		"test_a": true,
		"test_b": false,
		"test_c": false,
	}

	got := map[string]bool{}

	for tr := range ch {
		got[tr.Name] = tr.Pass()
	}

	if !maps.Equal(exp, got) {
		t.Fatal("expected:", exp, "got:", got)
	}
}

func TestRunnerWithBuiltinErrors(t *testing.T) {
	const ruleTemplate = `package test
	import rego.v1

	test_json_parsing if {
      x := json.unmarshal("%s")
	  x.test == 123
	}`

	testCases := []struct {
		desc                string
		json                string
		builtinErrors       bool
		strictBuiltinErrors bool
		wantErr             bool
	}{
		{
			desc:          "Valid JSON with flag enabled does not raise an error",
			json:          `{\"test\": 123}`,
			builtinErrors: true,
		},
		{
			desc:          "Invalid JSON with flag enabled raises an error",
			json:          `test: 123`,
			builtinErrors: true,
			wantErr:       true,
		},
		{
			desc: "Invalid JSON with flag disabled does not raise an error",
			json: `test: 123`,
		},
		{
			desc:                "Valid JSON with strict flag enabled does not raise an error",
			json:                `{\"test\": 123}`,
			strictBuiltinErrors: true,
		},
		{
			desc:                "Invalid JSON with strict flag enabled raises an error",
			json:                `test: 123`,
			strictBuiltinErrors: true,
			wantErr:             true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			d := test.TempDirOf(t, "builtin_error_test.rego", fmt.Sprintf(ruleTemplate, tc.json))
			paths := []string{d}
			modules, store, err := tester.Load(paths, nil)
			if err != nil {
				t.Fatal(err)
			}

			ctx := t.Context()
			txn := storage.NewTransactionOrDie(ctx, store)
			runner := tester.
				NewRunner().
				SetStore(store).
				SetModules(modules).
				RaiseBuiltinErrors(tc.builtinErrors).
				StrictBuiltinErrors(tc.strictBuiltinErrors)

			ch, err := runner.RunTests(ctx, txn)
			if err != nil {
				t.Fatal(err)
			}
			for result := range ch {
				if gotErr := result.Error != nil; gotErr != tc.wantErr {
					t.Errorf("wantErr = %v, gotErr = %v", tc.wantErr, gotErr)
				}
			}
		})
	}
}

func TestRunnerStrictBuiltinErrorsTakesPrecedence(t *testing.T) {
	files := map[string]string{
		"/test.rego": `package test

a if to_number("not a number")

b if to_number("not a number either")

test_both if {
	not a
	not b
}`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	ch, err := tester.NewRunner().
		SetStore(store).
		SetModules(modules).
		RaiseBuiltinErrors(true).
		StrictBuiltinErrors(true).
		RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	var results []*tester.Result
	for r := range ch {
		results = append(results, r)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}

	// Strict mode stops at the first error instead of collecting both as a list.
	tdErr, ok := errors.AsType[*topdown.Error](results[0].Error)
	if !ok {
		t.Fatalf("expected *topdown.Error, got %v (%[1]T)", results[0].Error)
	}
	if tdErr.Code != topdown.BuiltinErr {
		t.Fatalf("expected code %q, got %q", topdown.BuiltinErr, tdErr.Code)
	}
	if results[0].Fail {
		t.Fatal("expected the test to be reported as an error, not a failure")
	}
}

func TestRunnerStrictBuiltinErrorsParameterizedTest(t *testing.T) {
	const failingCases = `package test

test_3_divided_by[x] if {
	some x in [3, 0]
	3 / x != 1
}`

	const passingCase = `package test

test_3_divided_by[x] if {
	some x in [1, 0]
	3 / x == 3
}`

	testCases := []struct {
		note                string
		module              string
		strictBuiltinErrors bool
		wantCaseFail        map[string]bool
	}{
		{
			note:         "strict flag disabled reports each case",
			module:       failingCases,
			wantCaseFail: map[string]bool{"3": true, "0": true},
		},
		{
			note:         "strict flag disabled reports a passing case",
			module:       passingCase,
			wantCaseFail: map[string]bool{"1": false, "0": true},
		},
		{
			note:                "strict flag enabled reports the test as an error",
			module:              failingCases,
			strictBuiltinErrors: true,
		},
		{
			note:                "strict flag enabled drops a passing case",
			module:              passingCase,
			strictBuiltinErrors: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.note, func(t *testing.T) {
			modules, store, err := tester.Load([]string{test.TempDir(t, map[string]string{"/test.rego": tc.module})}, nil)
			if err != nil {
				t.Fatal(err)
			}

			ctx := t.Context()
			txn := storage.NewTransactionOrDie(ctx, store)
			defer store.Abort(ctx, txn)

			ch, err := tester.NewRunner().
				SetStore(store).
				SetModules(modules).
				StrictBuiltinErrors(tc.strictBuiltinErrors).
				RunTests(ctx, txn)
			if err != nil {
				t.Fatal(err)
			}

			var results []*tester.Result
			for r := range ch {
				results = append(results, r)
			}
			if len(results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(results))
			}
			r := results[0]

			if !tc.strictBuiltinErrors {
				if r.Error != nil || !r.Fail {
					t.Fatalf("expected a failure without an error, got fail=%v err=%v", r.Fail, r.Error)
				}
				if len(r.SubResults) != len(tc.wantCaseFail) {
					t.Fatalf("expected %d test cases, got %d", len(tc.wantCaseFail), len(r.SubResults))
				}
				for name, wantFail := range tc.wantCaseFail {
					sr, ok := r.SubResults[name]
					if !ok {
						t.Fatalf("expected test case %q", name)
					}
					if sr.Fail != wantFail {
						t.Errorf("test case %q: expected fail=%v, got %v", name, wantFail, sr.Fail)
					}
				}
				return
			}

			// Strict mode stops the query at 3 / 0, so no case results are reported.
			tdErr, ok := errors.AsType[*topdown.Error](r.Error)
			if !ok || tdErr.Code != topdown.BuiltinErr {
				t.Fatalf("expected a %q error, got %v (%[2]T)", topdown.BuiltinErr, r.Error)
			}
			if r.Fail {
				t.Fatal("expected the test to be reported as an error, not a failure")
			}
			if len(r.SubResults) != 0 {
				t.Fatalf("expected no test cases, got %d", len(r.SubResults))
			}
		})
	}
}

func TestRunnerStrictBuiltinErrorsWithCoverage(t *testing.T) {
	files := map[string]string{
		"/policy.rego": `package policy

allow if {
	input.n > 0
	10 / input.d > 1
}`,
		"/policy_test.rego": `package policy_test

import data.policy

test_ok if policy.allow with input as {"n": 1, "d": 2}

test_div_zero if policy.allow with input as {"n": 1, "d": 0}`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	cov := cover.New()
	ch, err := tester.NewRunner().
		SetStore(store).
		SetModules(modules).
		SetCoverageQueryTracer(cov).
		StrictBuiltinErrors(true).
		RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	results := map[string]*tester.Result{}
	for r := range ch {
		results[r.Name] = r
	}

	if r := results["test_ok"]; r == nil || !r.Pass() {
		t.Fatalf("expected test_ok to pass, got %v", r)
	}
	r := results["test_div_zero"]
	if r == nil {
		t.Fatal("expected a result for test_div_zero")
	}
	if tdErr, ok := errors.AsType[*topdown.Error](r.Error); !ok || tdErr.Code != topdown.BuiltinErr {
		t.Fatalf("expected a %q error, got %v (%[2]T)", topdown.BuiltinErr, r.Error)
	}

	report := cov.Report(modules)
	if len(report.Files) != len(modules) {
		t.Fatalf("expected %d files in coverage report, got %d", len(modules), len(report.Files))
	}
	if report.Coverage == 0 {
		t.Fatal("expected test coverage")
	}
}

func TestLoad_DefaultRegoVersion(t *testing.T) {
	tests := []struct {
		note    string
		module  string
		expErrs []string
	}{
		{
			note: "v0 module", // NOT default rego-version
			module: `package test

p[x] {
	x = "a"
}

test_p {
	p["a"]
}`,
			expErrs: []string{
				"test.rego:3: rego_parse_error: `if` keyword is required before rule body",
				"test.rego:3: rego_parse_error: `contains` keyword is required for partial set rules",
				"test.rego:7: rego_parse_error: `if` keyword is required before rule body",
			},
		},
		{
			note: "import rego.v1",
			module: `package test
import rego.v1

p contains x if {
	x := "a"
}

test_p if {
	"a" in p
}`,
		},
		{
			note: "v1 module", // default rego-version
			module: `package test

p contains x if {
	x := "a"
}

test_p if {
	"a" in p
}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			root := test.TempDirOf(t, "test.rego", tc.module)
			modules, store, err := tester.Load([]string{root}, nil)
			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}

				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("Expected error to contain:\n\n%q\n\nbut got:\n\n%v", expErr, err)
					}
				}
			} else {
				switch {
				case err != nil:
					t.Fatalf("Unexpected error: %v", err)
				case modules == nil:
					t.Fatal("Expected modules to be non-nil")
				case store == nil:
					t.Fatal("Expected store to be non-nil")
				}
			}
		})
	}
}

func TestRun_DefaultRegoVersion(t *testing.T) {
	v2Rule := func(s string) *ast.Rule {
		return ast.MustParseRuleWithOpts(s, ast.ParserOptions{RegoVersion: ast.RegoV2})
	}

	tests := []struct {
		note        string
		regoVersion ast.RegoVersion
		module      ast.Module
		expErrs     []string
	}{
		{
			note: "no v1 violations",
			module: ast.Module{
				Package: ast.MustParsePackage(`package test`),
				Rules: []*ast.Rule{
					ast.MustParseRule(`p[x] { x = "a" }`),
					ast.MustParseRule(`test_p { p["a"] }`),
				},
			},
		},
		{
			note: "v1 violations",
			module: ast.Module{
				Package: ast.MustParsePackage(`package test`),
				Imports: ast.MustParseImports(`
					import data.foo
					import data.bar as foo
				`),
				Rules: []*ast.Rule{
					ast.MustParseRule(`p[x] { x = "a" }`),
					ast.MustParseRule(`test_p { p["a"] }`),
				},
			},
			expErrs: []string{
				"rego_compile_error: import must not shadow import data.foo",
			},
		},
		{
			note:        "v2 default, no violations",
			regoVersion: ast.RegoV2,
			module: ast.Module{
				Package: ast.MustParsePackage(`package test`),
				Rules: []*ast.Rule{
					v2Rule(`p if { false or true }`),
					v2Rule(`test_p if { p }`),
				},
			},
		},
		{
			note:        "v2 default, v1 violations",
			regoVersion: ast.RegoV2,
			module: ast.Module{
				Package: ast.MustParsePackage(`package test`),
				Imports: ast.MustParseImports(`
					import data.foo
					import data.bar as foo
				`),
				Rules: []*ast.Rule{
					v2Rule(`p if { false or true }`),
					v2Rule(`test_p if { p }`),
				},
			},
			expErrs: []string{
				"rego_compile_error: import must not shadow import data.foo",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			store := inmem.New()
			ctx := t.Context()
			txn := storage.NewTransactionOrDie(ctx, store)
			defer store.Abort(ctx, txn)

			runner := tester.NewRunner().
				SetStore(store).
				SetModules(map[string]*ast.Module{"test": &tc.module}).
				SetTimeout(10 * time.Second)
			if tc.regoVersion != ast.RegoUndefined {
				runner = runner.SetDefaultRegoVersion(tc.regoVersion)
			}

			ch, err := runner.RunTests(ctx, txn)
			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}

				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("Expected error to contain:\n\n%q\n\nbut got:\n\n%v", expErr, err)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("Unexpected error: %v", err)
				} else if rs := channel.Collect(ch); len(rs) != 1 {
					t.Fatalf("Expected exactly one result but got: %v", rs)
				} else if rs[0].Fail {
					t.Fatal("Expected test to pass but it failed")
				}
			}
		})
	}
}

func TestReporterFormatsWithExplicitParallel(t *testing.T) {
	tests := []struct {
		note     string
		parallel int
		r        func(writer io.Writer) tester.Reporter
		exp      func(string)
	}{
		{
			note:     "Pretty Format",
			parallel: 10,
			r: func(w io.Writer) tester.Reporter {
				return tester.PrettyReporter{
					Output: w,
				}
			},
			exp: func(output string) {
				exp := `PASS: 4/4
`
				if exp != output {
					t.Fatalf("Expected (%d bytes):\n\n%v\n\nGot (%d bytes):\n\n%v", len(exp), exp, len(output), output)
				}
			},
		},
		{
			note:     "JSON Format",
			parallel: 10,
			r: func(w io.Writer) tester.Reporter {
				return tester.JSONReporter{
					Output: w,
				}
			},
			exp: func(output string) {
				// the order of the tests and filepath and duration will be different each execution
				var r []*tester.Result
				if err := json.Unmarshal([]byte(output), &r); err != nil {
					t.Fatalf("Unexpected error: %v", err)
				}
				if len(r) != 4 {
					t.Fatalf("Expected exactly 4 results but got: %v", r)
				}
			},
		},
		{
			note:     "Go Bench Format",
			parallel: 10,
			r: func(w io.Writer) tester.Reporter {
				return tester.PrettyReporter{
					Output:                 w,
					BenchMarkGoBenchFormat: true,
				}
			},
			exp: func(output string) {
				exp := `PASS: 4/4
`
				if exp != output {
					t.Fatalf("Expected (%d bytes):\n\n%v\n\nGot (%d bytes):\n\n%v", len(exp), exp, len(output), output)
				}
			},
		},
	}

	files := map[string]string{
		"/test.rego": `package test
		import rego.v1

		test_a if { print("A") }
		test_a if { print("A") }
		test_a if { print("A") }
		test_a if { print("A") }`,
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			paths := []string{test.TempDir(t, files)}
			modules, store, err := tester.Load(paths, nil)
			if err != nil {
				t.Fatal(err)
			}

			txn := storage.NewTransactionOrDie(t.Context(), store)
			runner := tester.NewRunner().SetStore(store).SetModules(modules).CapturePrintOutput(true)
			ch, err := runner.RunTests(t.Context(), txn)
			if err != nil {
				t.Fatal(err)
			}

			buf := new(bytes.Buffer)
			if err := tc.r(buf).Report(ch); err != nil {
				t.Fatal(err)
			}

			tc.exp(buf.String())
		})
	}
}

func TestResultJSONRoundTrip(t *testing.T) {
	loc := ast.NewLocation([]byte("data.foo"), "test.rego", 3, 5)

	tests := []struct {
		note string
		err  error
		// exp is the error the round-tripped Result is expected to carry. It
		// is nil for errors that have no JSON representation of their own:
		// those marshal to an empty object, so only the presence of an error
		// survives the round trip.
		exp error
	}{
		{
			note: "plain error",
			err:  errors.New("test error"),
		},
		{
			note: "topdown error",
			err:  &topdown.Error{Code: topdown.CancelErr, Message: "context deadline exceeded"},
			exp:  &topdown.Error{Code: topdown.CancelErr, Message: "context deadline exceeded"},
		},
		{
			note: "topdown error with location",
			err:  &topdown.Error{Code: topdown.InternalErr, Message: "boom", Location: loc},
			exp:  &topdown.Error{Code: topdown.InternalErr, Message: "boom", Location: loc},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			result := &tester.Result{Name: "test_a", Error: tc.err}

			var act tester.Result
			if err := util.UnmarshalJSON(util.MustMarshalJSON(result), &act); err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			if act.Error == nil {
				t.Fatal("Expected error to survive the round trip, got nil")
			}

			if tc.exp == nil {
				return
			}

			if act.Error.Error() != tc.exp.Error() {
				t.Fatalf("Expected error %q, got %q", tc.exp.Error(), act.Error.Error())
			}
		})
	}
}

func TestResultUnmarshalJSONEvalError(t *testing.T) {
	// Payload as emitted by `opa test --format json` when a test errors out.
	bs := []byte(`{
		"location": {"file": "main_test.rego", "row": 285, "col": 1},
		"package": "data.regal.main_test",
		"name": "test_lint_from_stdin",
		"error": {"code": "eval_cancel_error", "message": "context deadline exceeded"},
		"duration": 5009256675
	}`)

	var result tester.Result
	if err := util.UnmarshalJSON(bs, &result); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if result.Error == nil {
		t.Fatal("Expected error, got nil")
	}

	tdErr, ok := errors.AsType[*topdown.Error](result.Error)
	if !ok {
		t.Fatalf("Expected *topdown.Error, got %T", result.Error)
	}

	if tdErr.Code != topdown.CancelErr {
		t.Errorf("Expected code %q, got %q", topdown.CancelErr, tdErr.Code)
	}

	if exp := "context deadline exceeded"; tdErr.Message != exp {
		t.Errorf("Expected message %q, got %q", exp, tdErr.Message)
	}
}

func TestResultUnmarshalJSONStackTrace(t *testing.T) {
	// Payload as emitted by `opa test --format json`.
	bs := []byte(`{
		"location": {"file": "test.rego", "row": 8, "col": 1},
		"package": "data.test",
		"name": "test_conflict",
		"error": {
			"code": "eval_conflict_error",
			"message": "complete rules must not produce multiple outputs",
			"location": {"file": "test.rego", "row": 5, "col": 1},
			"stack_trace": [
				{"query_id": 2, "location": {"file": "test.rego", "row": 5, "col": 16}},
				{"query_id": 1, "location": {"file": "test.rego", "row": 8, "col": 2}}
			]
		},
		"duration": 1000
	}`)

	var result tester.Result
	if err := util.UnmarshalJSON(bs, &result); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	tdErr, ok := errors.AsType[*topdown.Error](result.Error)
	if !ok {
		t.Fatalf("Expected *topdown.Error, got %T", result.Error)
	}

	// Location.Text is json:"-", so round-tripped frames carry no source snippet.
	exp := "  test.rego:5\n  test.rego:8"

	if act := tdErr.StackTrace.String(); act != exp {
		t.Errorf("Expected stack trace\n%s\n\ngot\n%s", exp, act)
	}
}

func TestRunTestsDoesNotMutateInternedTestCaseRef(t *testing.T) {
	before := ast.Interned.Refs.InternalTestCase[0]
	modules := map[string]*ast.Module{
		"test.rego": ast.MustParseModule(`package test
			test_cases[x] if { some x in ["foo", "bar"] }`),
	}

	store := inmem.New()
	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	defer store.Abort(ctx, txn)

	ch, err := tester.NewRunner().SetStore(store).SetModules(modules).RunTests(ctx, txn)
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}
	for r := range ch {
		if !r.Pass() {
			t.Fatalf("Expected test to pass, got %v", r)
		}
	}

	if act := ast.Interned.Refs.InternalTestCase[0]; act != before {
		t.Errorf("ast.Interned.Refs.InternalTestCase was mutated: %p -> %p", before, act)
	}
}

func registerSleepBuiltin() {
	ast.RegisterBuiltin(&ast.Builtin{
		Name: "test.sleep",
		Decl: types.NewFunction(
			types.Args(types.S),
			types.Nl,
		),
	})

	topdown.RegisterBuiltinFunc("test.sleep", func(_ topdown.BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
		d, _ := time.ParseDuration(string(operands[0].Value.(ast.String)))
		time.Sleep(d)
		return iter(ast.NullTerm())
	})
}

func TestRunnerAttachesNoTracerToTestsWithoutCases(t *testing.T) {
	decl := &ast.Builtin{
		Name: "tracers",
		Decl: types.NewFunction(types.Args(types.N), types.N),
	}

	builtin := &tester.Builtin{
		Decl: decl,
		Func: rego.Function1(
			&rego.Function{Name: decl.Name, Decl: decl.Decl},
			func(bctx rego.BuiltinContext, _ *ast.Term) (*ast.Term, error) {
				return ast.IntNumberTerm(len(bctx.QueryTracers)), nil
			},
		),
	}

	files := map[string]string{
		"/test.rego": `package test

		test_plain if { tracers(0) == 0 }`,
	}

	modules, store, err := tester.Load([]string{test.TempDir(t, files)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, store)
	runner := tester.NewRunner().SetStore(store).SetModules(modules).AddCustomBuiltins([]*tester.Builtin{builtin})
	ch, err := runner.RunTests(ctx, txn)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}
	for tr := range ch {
		got[tr.Name] = tr.Pass()
	}

	exp := map[string]bool{"test_plain": true}
	if !maps.Equal(exp, got) {
		t.Fatal("expected:", exp, "got:", got)
	}
}
