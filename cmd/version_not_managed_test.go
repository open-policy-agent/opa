// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !opa_managed

package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/internal/versioncheck"
)

func TestGenerateCmdOutputWithCheckFlagNoError(t *testing.T) {
	// to support testing on all supported platforms
	downloadLink := fmt.Sprintf("https://openpolicyagent.org/downloads/v100.0.0/opa_%v_%v",
		runtime.GOOS, runtime.GOARCH)

	if runtime.GOARCH == "arm64" {
		downloadLink = fmt.Sprintf("%v_static", downloadLink)
	}

	if strings.HasPrefix(runtime.GOOS, "win") {
		downloadLink = fmt.Sprintf("%v.exe", downloadLink)
	}

	resp := &versioncheck.GitHubRelease{
		TagName:      "v100.0.0",
		Download:     downloadLink,
		ReleaseNotes: "https://github.com/open-policy-agent/opa/releases/tag/v100.0.0",
	}

	// test server
	baseURL, teardown := getTestServer(resp, http.StatusOK)
	defer teardown()

	t.Setenv("OPA_VERSION_CHECK_SERVICE_URL", baseURL)
	t.Setenv("OPA_VERSION_CHECK_ENABLED", "")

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
		"Latest Upstream Version",
		"Release Notes",
		"Download",
		"Rego Version",
	})
}

func TestGenerateCmdOutputWithCheckFlagDisableEnv(t *testing.T) {
	t.Setenv("OPA_VERSION_CHECK_ENABLED", "false")

	var stdout bytes.Buffer

	if err := generateCmdOutput(&stdout, true); err != nil {
		t.Fatal(err)
	}

	if exp := "Version Check: disabled by the OPA_VERSION_CHECK_ENABLED environment variable"; !strings.Contains(stdout.String(), exp) {
		t.Fatalf("Expected output to contain %q but got:\n%s", exp, stdout.String())
	}
}

func TestGenerateCmdOutputWithCheckFlagInvalidEnv(t *testing.T) {
	t.Setenv("OPA_VERSION_CHECK_ENABLED", "no")

	var stdout bytes.Buffer

	err := generateCmdOutput(&stdout, true)
	exp := `invalid value "no" of OPA_VERSION_CHECK_ENABLED environment variable: must be a boolean`
	if err == nil || err.Error() != exp {
		t.Fatalf("Expected error %q but got %v", exp, err)
	}
}

func TestCheckOPAUpdateBadURL(t *testing.T) {
	url := "http://foo:8112"
	t.Setenv("OPA_VERSION_CHECK_SERVICE_URL", url)
	t.Setenv("OPA_VERSION_CHECK_ENABLED", "")

	var stdout bytes.Buffer
	err := checkOPAUpdate(t.Context(), &stdout)
	if err == nil {
		t.Fatal("Expected error but got nil")
	}
}

func getTestServer(update any, statusCode int) (baseURL string, teardownFn func()) {
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)

	mux.HandleFunc("/repos/open-policy-agent/opa/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(statusCode)
		bs, _ := json.Marshal(update)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bs)
	})
	return ts.URL, ts.Close
}
