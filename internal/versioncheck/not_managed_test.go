// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !opa_managed

package versioncheck

import "testing"

func TestEnabled(t *testing.T) {
	testCases := []struct {
		name   string
		value  string
		exp    bool
		expErr string
	}{
		{name: "unset", value: "", exp: true},
		{name: "true", value: "true", exp: true},
		{name: "one", value: "1", exp: true},
		{name: "false", value: "false", exp: false},
		{name: "zero", value: "0", exp: false},
		{name: "invalid", value: "no", expErr: `invalid value "no" of OPA_VERSION_CHECK_ENABLED environment variable: must be a boolean`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPA_VERSION_CHECK_ENABLED", tc.value)

			enabled, err := Enabled()
			if tc.expErr != "" {
				if err == nil || err.Error() != tc.expErr {
					t.Fatalf("Expected error %q but got %v", tc.expErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if enabled != tc.exp {
				t.Fatalf("Expected enabled to be %v but got %v", tc.exp, enabled)
			}
		})
	}
}
