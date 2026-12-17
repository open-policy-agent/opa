// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build opa_managed

package cmd

import (
	"bytes"
	"strings"
	"testing"
)

func TestGenerateCmdOutputWithCheckFlagManaged(t *testing.T) {
	var stdout bytes.Buffer

	if err := generateCmdOutput(&stdout, true); err != nil {
		t.Fatal(err)
	}

	expectOutputKeys(t, stdout.String(), []string{
		"Version",
		"Build Commit",
		"Build Timestamp",
		"Build Hostname",
		"Go Version",
		"Platform",
		"WebAssembly",
		"Rego Version",
		"Version Check",
	})

	if exp := "Version Check: disabled in this build"; !strings.Contains(stdout.String(), exp) {
		t.Fatalf("Expected output to contain %q but got:\n%s", exp, stdout.String())
	}
}
