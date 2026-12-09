// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package apis

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/config"
)

func TestParse(t *testing.T) {
	tests := []struct {
		note       string
		raw        []byte
		wantPolicy bool
		wantErr    bool
	}{
		{"nil", nil, false, false},
		{"null", []byte("null"), false, false},
		{"empty object", []byte("{}"), false, false},
		{"policy", []byte(`{"policy": {"allowed_packages": ["a"]}}`), true, false},
		{"not an object", []byte(`[]`), false, true},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			a, err := Parse(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
			if err == nil && (a.Policy != nil) != tc.wantPolicy {
				t.Fatalf("Policy set = %v, want %v", a.Policy != nil, tc.wantPolicy)
			}
		})
	}
}

// The server.apis options are registered, so they are not reported as unknown.
func TestConfigSpecsRegistered(t *testing.T) {
	tests := []struct {
		note     string
		yaml     string
		wantWarn bool
	}{
		{"known options", `
server:
  apis:
    policy:
      protected_packages: [system]
      allowed_packages: [system.log]
`, false},
		{"unknown api", `
server:
  apis:
    bogus: {}
`, true},
		{"unknown policy option", `
server:
  apis:
    policy:
      bogus: []
`, true},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			c, err := config.ParseConfig([]byte(tc.yaml), "id")
			if err != nil {
				t.Fatal(err)
			}
			warned := strings.Contains(strings.Join(c.Warnings, "\n"), "bogus")
			if warned != tc.wantWarn {
				t.Fatalf("warnings %q, want warning for bogus: %v", c.Warnings, tc.wantWarn)
			}
		})
	}
}
