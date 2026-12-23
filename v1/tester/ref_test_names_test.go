// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package tester_test

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/tester"
	"github.com/open-policy-agent/opa/v1/util/test"
)

// TestRunRefTestNames is a regression test for issue #9724: tests whose names
// are refs (e.g. test_strings.case.lower_a) must be evaluated individually.
func TestRunRefTestNames(t *testing.T) {
	files := map[string]string{
		"/p_test.rego": `package p
			import rego.v1

			test_strings.case.lower_a if "a" == lower("a")
			test_strings.case.lower_b if "b" == lower("b")
			test_strings.case.upper_c if "C" == lower("C")
		`,
		"/q_test.rego": `package q
			import rego.v1

			test_this["a"] if "a" == lower("a")
			test_this["b"] if "b" == lower("b")
			test_this["c"] if "C" == lower("C")
		`,
		"/r_test.rego": `package r
			import rego.v1

			# A single ref-named test must be checked at its full path.
			test_single.x if true
			test_single_fail.x if false

			# Refs before the test name segment.
			a.b.test_nested.case.one if true
			a.b.test_nested.case.two if false
		`,
		"/s_test.rego": `package s
			import rego.v1

			# Genuine duplicates of ref-named tests are still renamed.
			test_dup.a if true
			test_dup.b if true
			test_dup.a if true

			# A ref-named test that conflicts with a test of the same name is renamed.
			test_conflict if true
			test_conflict.foo if true
		`,
		"/t_test.rego": `package t
			import rego.v1

			todo_test_skip.a if true
			todo_test_skip.b if false

			# Parameterized ref-named tests report their cases relative to the full ref.
			test_cases.a[k] if k := "q"
			test_cases.b[k] if k := "r"
			test_cases.b[k] if k := "s"
		`,
	}

	want := expectedTestResults{
		{"data.p", "test_strings.case.lower_a"}: {false, false, false, nil},
		{"data.p", "test_strings.case.lower_b"}: {false, false, false, nil},
		{"data.p", "test_strings.case.upper_c"}: {false, true, false, nil},
		{"data.q", "test_this.a"}:               {false, false, false, nil},
		{"data.q", "test_this.b"}:               {false, false, false, nil},
		{"data.q", "test_this.c"}:               {false, true, false, nil},
		{"data.r", "test_single.x"}:             {false, false, false, nil},
		{"data.r", "test_single_fail.x"}:        {false, true, false, nil},
		{"data.r", "a.b.test_nested.case.one"}:  {false, false, false, nil},
		{"data.r", "a.b.test_nested.case.two"}:  {false, true, false, nil},
		{"data.s", "test_dup.a"}:                {false, false, false, nil},
		{"data.s", "test_dup.b"}:                {false, false, false, nil},
		{"data.s", "test_dup#02.a"}:             {false, false, false, nil},
		{"data.s", "test_conflict"}:             {false, false, false, nil},
		{"data.s", "test_conflict#01.foo"}:      {false, false, false, nil},
		{"data.t", "todo_test_skip.a"}:          {false, false, true, nil},
		{"data.t", "todo_test_skip.b"}:          {false, false, true, nil},
		{"data.t", "test_cases.a"}: {false, false, false, map[string]expectedTestResult{
			"q": {false, false, false, nil},
		}},
		{"data.t", "test_cases.b"}: {false, false, false, map[string]expectedTestResult{
			"r": {false, false, false, nil},
		}},
		{"data.t", "test_cases#02.b"}: {false, false, false, map[string]expectedTestResult{
			"s": {false, false, false, nil},
		}},
	}

	d := test.TempDir(t, files)

	conf := testRunConfig{}
	rs, _ := doTestRunWithTmpDir(t, d, conf)
	validateTestResults(t, want, rs, conf)

	// opa test --bench evaluates todo_test_ rules instead of skipping them, so a
	// todo_test_ rule that is false is reported as FAIL. This predates #9724 and
	// also happens for plain todo_test_ rules, so the benchmark pass only checks
	// the other ref-named tests.
	benchWant := expectedTestResults{}
	for k, v := range want {
		if !strings.HasPrefix(k[1], "todo_test_") {
			benchWant[k] = v
		}
	}
	benchConf := testRunConfig{bench: true}
	benchRs, _ := doTestRunWithTmpDir(t, d, benchConf)
	var benchFiltered []*tester.Result
	for _, r := range benchRs {
		if !strings.HasPrefix(r.Name, "todo_test_") {
			benchFiltered = append(benchFiltered, r)
		}
	}
	validateTestResults(t, benchWant, benchFiltered, benchConf)
}

// TestRunRefTestNamesFilter checks that --run filters can select ref-named
// tests by the segments following the test name.
func TestRunRefTestNamesFilter(t *testing.T) {
	files := map[string]string{
		"/p_test.rego": `package p
			import rego.v1

			test_strings.case.lower_a if true
			test_strings.case.lower_b if true
			test_strings.case.upper_c if false
			todo_test_later.x if true
		`,
	}

	cases := []struct {
		regex string
		want  expectedTestResults
	}{
		{"lower_b$", expectedTestResults{
			{"data.p", "test_strings.case.lower_b"}: {false, false, false, nil},
		}},
		{"upper_c", expectedTestResults{
			{"data.p", "test_strings.case.upper_c"}: {false, true, false, nil},
		}},
		{"test_strings", expectedTestResults{
			{"data.p", "test_strings.case.lower_a"}: {false, false, false, nil},
			{"data.p", "test_strings.case.lower_b"}: {false, false, false, nil},
			{"data.p", "test_strings.case.upper_c"}: {false, true, false, nil},
		}},
		{"todo_test_later.x", expectedTestResults{
			{"data.p", "todo_test_later.x"}: {false, false, true, nil},
		}},
	}

	d := test.TempDir(t, files)
	for _, tc := range cases {
		t.Run(tc.regex, func(t *testing.T) {
			conf := testRunConfig{filter: tc.regex}
			rs, _ := doTestRunWithTmpDir(t, d, conf)
			validateTestResults(t, tc.want, rs, conf)
		})
	}
}
