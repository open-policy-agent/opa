// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build opa_managed

package cmd

import "testing"

func TestInitRuntimeVersionCheckEnabledEnv(t *testing.T) {
	testCases := []struct {
		name, value      string
		skipVersionCheck bool
	}{
		{name: "unset"},
		{name: "true", value: "true"},
		{name: "false", value: "false"},
		{name: "invalid", value: "no"},
		{name: "skipped by flag", skipVersionCheck: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPA_VERSION_CHECK_ENABLED", tc.value)

			params := newTestRunParams()
			params.skipVersionCheck = tc.skipVersionCheck

			rt, err := initRuntime(t.Context(), params, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if rt.Params.EnableVersionCheck {
				t.Fatal("Expected EnableVersionCheck to be false")
			}
		})
	}
}
