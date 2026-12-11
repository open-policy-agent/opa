// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !opa_managed

package cmd

import "testing"

func TestInitRuntimeVersionCheckEnabledEnv(t *testing.T) {
	testCases := []struct {
		name             string
		value            string
		skipVersionCheck bool
		exp              bool
		expErr           string
	}{
		{name: "unset", exp: true},
		{name: "true", value: "true", exp: true},
		{name: "false", value: "false", exp: false},
		{name: "skipped by flag", value: "true", skipVersionCheck: true, exp: false},
		{name: "skipped by flag, invalid value", value: "no", skipVersionCheck: true, exp: false},
		{name: "invalid", value: "no", expErr: `invalid value "no" of OPA_VERSION_CHECK_ENABLED environment variable: must be a boolean`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPA_VERSION_CHECK_ENABLED", tc.value)

			params := newTestRunParams()
			params.skipVersionCheck = tc.skipVersionCheck

			rt, err := initRuntime(t.Context(), params, nil, false)
			if tc.expErr != "" {
				if err == nil || err.Error() != tc.expErr {
					t.Fatalf("Expected error %q but got %v", tc.expErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rt.Params.EnableVersionCheck != tc.exp {
				t.Fatalf("Expected EnableVersionCheck to be %v but got %v", tc.exp, rt.Params.EnableVersionCheck)
			}
		})
	}
}
