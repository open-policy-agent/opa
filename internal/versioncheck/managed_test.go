// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build opa_managed

package versioncheck

import "testing"

func TestEnabled(t *testing.T) {
	for _, value := range []string{"", "true", "false", "no"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("OPA_VERSION_CHECK_ENABLED", value)

			enabled, err := Enabled()
			if err != nil {
				t.Fatal(err)
			}
			if enabled {
				t.Fatal("Expected the version check to be disabled")
			}
		})
	}
}
