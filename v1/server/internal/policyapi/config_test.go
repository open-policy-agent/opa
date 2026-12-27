// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package policyapi_test

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/config"
	"github.com/open-policy-agent/opa/v1/server/internal/apis"
	"github.com/open-policy-agent/opa/v1/server/internal/policyapi"
)

// parse builds the matcher from a raw server.apis config.
func parse(raw []byte) (*policyapi.Matcher, error) {
	a, err := apis.Parse(raw)
	if err != nil {
		return nil, err
	}
	return a.Policy.Matcher()
}

func TestMatcher(t *testing.T) {
	tests := []struct {
		note          string
		config        string
		pkg           string
		wantProtected bool
	}{
		{"undefined config", ``, "system.authz", true},
		{"undefined config, other", ``, "app.foo", false},
		{"system itself", ``, "system", true},
		{"segment boundary", ``, "systemx.foo", false},
		{"null protected", `{"policy": {"protected_packages": null}}`, "system.authz", true},
		{"empty policy", `{"policy": {}}`, "system.authz", true},
		{"allowed carve-out wins (2 vs 1)", `{"policy": {"allowed_packages": ["system.log"]}}`, "system.log.mask", false},
		{"carve-out leaves siblings protected", `{"policy": {"allowed_packages": ["system.log"]}}`, "system.authz", true},
		{"tie goes to protected", `{"policy": {"allowed_packages": ["system"]}}`, "system.authz", true},
		{"extra protected", `{"policy": {"protected_packages": ["system", "authz"]}}`, "authz.x", true},
		{"extra protected, no match", `{"policy": {"protected_packages": ["system", "authz"]}}`, "app.foo", false},
		{"longer protected beats carve-out: entry itself", `{"policy": {"protected_packages": ["system.authz.foo"], "allowed_packages": ["system.authz"]}}`, "system.authz.foo", true},
		{"longer protected beats carve-out: below entry", `{"policy": {"protected_packages": ["system.authz.foo"], "allowed_packages": ["system.authz"]}}`, "system.authz.foo.bar", true},
		{"longer protected beats carve-out: sibling of entry", `{"policy": {"protected_packages": ["system.authz.foo"], "allowed_packages": ["system.authz"]}}`, "system.authz.bar", false},
		{"longer protected beats carve-out: carve-out itself", `{"policy": {"protected_packages": ["system.authz.foo"], "allowed_packages": ["system.authz"]}}`, "system.authz", false},
		{"replace semantics", `{"policy": {"protected_packages": ["authz"]}}`, "system.authz", false},
		{"empty disables", `{"policy": {"protected_packages": []}}`, "system.authz", false},
		{"carve-out outside protected packages is a no-op", `{"policy": {"allowed_packages": ["app"]}}`, "app.foo", false},
		{"package named data", `{"policy": {"protected_packages": ["data.example"]}}`, "data.example.x", true},
		{"package named data, other package", `{"policy": {"protected_packages": ["data.example"]}}`, "example.x", false},
		{"ref form protects nothing", `{"policy": {"protected_packages": ["data.system"]}}`, "system.authz", false},
		{"bare data", `{"policy": {"protected_packages": ["data"]}}`, "data.anything", true},
		{"carve-out outside protected packages leaves system protected", `{"policy": {"allowed_packages": ["app"]}}`, "system.foo", true},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			m, err := parse([]byte(tc.config))
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Protected(strings.Split(tc.pkg, ".")); got != tc.wantProtected {
				t.Fatalf("Protected(%q) = %v, want %v", tc.pkg, got, tc.wantProtected)
			}
		})
	}
}

func TestSystemAllowed(t *testing.T) {
	tests := []struct {
		note        string
		config      string
		wantAllowed bool
	}{
		{"default", ``, false},
		{"system explicitly protected", `{"policy": {"protected_packages": ["system"]}}`, false},
		{"disabled", `{"policy": {"protected_packages": []}}`, true},
		{"not covering system", `{"policy": {"protected_packages": ["authz"]}}`, true},
		{"system carved out by longer entry only", `{"policy": {"allowed_packages": ["system.log"]}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			m, err := parse([]byte(tc.config))
			if err != nil {
				t.Fatal(err)
			}
			if got := m.SystemAllowed(); got != tc.wantAllowed {
				t.Fatalf("got %v, want %v", got, tc.wantAllowed)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		note   string
		config string
	}{
		{"empty entry", `{"policy": {"protected_packages": [""]}}`},
		{"empty segment", `{"policy": {"protected_packages": ["system..authz"]}}`},
		{"leading dot", `{"policy": {"protected_packages": [".system"]}}`},
		{"trailing dot", `{"policy": {"protected_packages": ["system."]}}`},
		{"invalid segment", `{"policy": {"protected_packages": ["sys-tem"]}}`},
		{"wrong type", `{"policy": {"protected_packages": "system"}}`},
		{"not an object", `[]`},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			if _, err := parse([]byte(tc.config)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestParseFromYAMLConfig(t *testing.T) {
	tests := []struct {
		note          string
		yaml          string
		wantProtected bool // system.authz protected
	}{
		{"no value (null)", `
server:
  apis:
    policy:
      protected_packages:
`, true},
		{"empty list", `
server:
  apis:
    policy:
      protected_packages: []
`, false},
		{"no policy key", `
server:
  apis: {}
`, true},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			c, err := config.ParseConfig([]byte(tc.yaml), "id")
			if err != nil {
				t.Fatal(err)
			}
			m, err := parse(c.Server.APIs)
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Protected([]string{"system", "authz"}); got != tc.wantProtected {
				t.Fatalf("got %v, want %v", got, tc.wantProtected)
			}
		})
	}
}

func TestParseEmptyInput(t *testing.T) {
	tests := []struct {
		note string
		raw  []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"whitespace", []byte(" \n")},
		{"null", []byte("null")},
		{"empty object", []byte("{}")},
		{"policy null", []byte(`{"policy": null}`)},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			m, err := parse(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if !m.Protected([]string{"system", "authz"}) {
				t.Fatal("expected the default: system protected")
			}
			if m.Protected([]string{"app"}) {
				t.Fatal("expected app not protected")
			}
		})
	}
}
