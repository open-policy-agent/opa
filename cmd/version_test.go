// Copyright 2020 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestGenerateCmdOutputDisableCheckFlag(t *testing.T) {
	var stdout bytes.Buffer

	if err := generateCmdOutput(&stdout, false); err != nil {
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
	})
}

func expectOutputKeys(t *testing.T, stdout string, expectedKeys []string) {
	t.Helper()

	lines := strings.Split(strings.Trim(stdout, "\n"), "\n")
	gotKeys := make([]string, 0, len(lines))

	for _, line := range lines {
		key, _, _ := strings.Cut(line, ":")
		gotKeys = append(gotKeys, key)
	}

	slices.Sort(expectedKeys)
	if len(expectedKeys) != len(gotKeys) {
		t.Fatalf("expected %v but got %v", expectedKeys, gotKeys)
	}

	slices.Sort(gotKeys)
	for i, got := range gotKeys {
		if expectedKeys[i] != got {
			t.Fatalf("expected %v but got %v", expectedKeys, gotKeys)
		}
	}
}

func TestIsStaticBinary(t *testing.T) {
	for arg0, exp := range map[string]bool{
		"opa_linux_amd64_static":        true,
		"./opa_darwin_arm64_static":     true,
		"/usr/local/bin/opa_static":     true,
		"opa_linux_amd64":               false,
		"opa":                           false,
		"/opt/opa_static/bin/opa":       false,
		"opa_linux_amd64_static.sha256": false,
	} {
		if got := isStaticBinary(arg0); got != exp {
			t.Errorf("%s: expected %v, got %v", arg0, exp, got)
		}
	}
}
