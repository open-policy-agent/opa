// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
)

const protectedPackageMessage = "policy API access to protected packages is not allowed"

func policyAPIConfig(protected, allowed string) string {
	var opts []string
	if protected != "" {
		opts = append(opts, `"protected_packages": `+protected)
	}
	if allowed != "" {
		opts = append(opts, `"allowed_packages": `+allowed)
	}
	return `{"server": {"apis": {"policy": {` + strings.Join(opts, ",") + `}}}}`
}

// seedPolicies writes modules directly to the store, bypassing the Policy API.
func seedPolicies(t *testing.T, f *fixture, modules map[string]string) {
	t.Helper()
	ctx := t.Context()
	txn := storage.NewTransactionOrDie(ctx, f.server.store, storage.WriteParams)
	for id, mod := range modules {
		if err := f.server.store.UpsertPolicy(ctx, txn, id, []byte(mod)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.server.store.Commit(ctx, txn); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyAPIProtectedPackages(t *testing.T) {
	t.Parallel()

	const (
		def         = "default"
		off         = "disabled"
		log_allowed = "allowed system.log"
		extra       = "protected system, authz"
	)

	configs := map[string]string{
		def:         ``,
		off:         policyAPIConfig(`[]`, ``),
		log_allowed: policyAPIConfig(``, `["system.log"]`),
		extra:       policyAPIConfig(`["system", "authz"]`, ``),
	}

	// ids are deliberately unrelated to the packages
	seed := map[string]string{
		"s1": "package system.authz\nallow := true",
		"a1": "package app.x\np := 1",
		"l1": "package system.log\nmask := []",
		"z1": "package authz.helper\nq := 1",
	}

	ok := http.StatusOK
	bad := http.StatusBadRequest

	tests := []struct {
		note   string
		method string
		path   string
		body   string
		want   map[string]int
	}{
		{
			note:   "PUT new system module",
			method: http.MethodPut, path: "/policies/n1", body: "package system.authz\nallow := true",
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "PUT new carved-out module",
			method: http.MethodPut, path: "/policies/n1", body: "package system.log.extra\nx := 1",
			want: map[string]int{def: bad, off: ok, log_allowed: ok, extra: bad},
		},
		{
			note:   "PUT new non-system module",
			method: http.MethodPut, path: "/policies/n1", body: "package app.y\nx := 1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: ok},
		},
		{
			note:   "PUT new module in extra protected package",
			method: http.MethodPut, path: "/policies/n1", body: "package authz.x\nx := 1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: bad},
		},
		{
			note:   "PUT existing system id with non-system body",
			method: http.MethodPut, path: "/policies/s1", body: "package app.z\nx := 1",
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "PUT existing system id with unchanged body",
			method: http.MethodPut, path: "/policies/s1", body: seed["s1"],
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "PUT existing non-system id with system body",
			method: http.MethodPut, path: "/policies/a1", body: "package system.authz\nallow := true",
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "PUT existing carved-out id",
			method: http.MethodPut, path: "/policies/l1", body: "package system.log\nmask := [1]",
			want: map[string]int{def: bad, off: ok, log_allowed: ok, extra: bad},
		},
		{
			note:   "DELETE system module",
			method: http.MethodDelete, path: "/policies/s1",
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "DELETE non-system module",
			method: http.MethodDelete, path: "/policies/a1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: ok},
		},
		{
			note:   "DELETE module in extra protected package",
			method: http.MethodDelete, path: "/policies/z1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: bad},
		},
		{
			note:   "DELETE missing module",
			method: http.MethodDelete, path: "/policies/missing",
			want: map[string]int{def: http.StatusNotFound, off: http.StatusNotFound, log_allowed: http.StatusNotFound, extra: http.StatusNotFound},
		},
		{
			note:   "GET system module",
			method: http.MethodGet, path: "/policies/s1",
			want: map[string]int{def: bad, off: ok, log_allowed: bad, extra: bad},
		},
		{
			note:   "GET non-system module",
			method: http.MethodGet, path: "/policies/a1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: ok},
		},
		{
			note:   "GET module in extra protected package",
			method: http.MethodGet, path: "/policies/z1",
			want: map[string]int{def: ok, off: ok, log_allowed: ok, extra: bad},
		},
		{
			note:   "GET missing module",
			method: http.MethodGet, path: "/policies/missing",
			want: map[string]int{def: http.StatusNotFound, off: http.StatusNotFound, log_allowed: http.StatusNotFound, extra: http.StatusNotFound},
		},
	}

	// The response must not reveal packages, matched entries or config keys.
	forbidden := []string{"system", "authz", "protected_packages", "allowed_packages", "server.apis", "log", "app"}

	// Every case must state its expectation for every config, and only for
	// known configs; otherwise a missing or misspelled key would silently
	// expect status 0.
	for _, tc := range tests {
		for name := range configs {
			if _, ok := tc.want[name]; !ok {
				t.Fatalf("case %q: missing expected status for config %q", tc.note, name)
			}
		}
		for name := range tc.want {
			if _, ok := configs[name]; !ok {
				t.Fatalf("case %q: expected status for unknown config %q", tc.note, name)
			}
		}
	}

	for _, tc := range tests {
		for name, cfg := range configs {
			t.Run(tc.note+"/"+name, func(t *testing.T) {
				t.Parallel()

				f := newFixtureWithConfig(t, cfg)
				seedPolicies(t, f, seed)

				req := newReqV1(tc.method, tc.path, tc.body)
				f.server.Handler.ServeHTTP(f.recorder, req)

				if f.recorder.Code != tc.want[name] {
					t.Fatalf("expected %d, got %d: %s", tc.want[name], f.recorder.Code, f.recorder.Body)
				}

				if f.recorder.Code == bad {
					var resp struct {
						Message string `json:"message"`
					}
					if err := json.Unmarshal(f.recorder.Body.Bytes(), &resp); err != nil {
						t.Fatal(err)
					}
					if resp.Message != protectedPackageMessage {
						t.Fatalf("unexpected message %q", resp.Message)
					}
					body := f.recorder.Body.String()
					for _, s := range forbidden {
						if strings.Contains(body, s) {
							t.Fatalf("response leaks %q: %s", s, body)
						}
					}
				}
			})
		}
	}
}

func TestPolicyAPIListOmitsProtected(t *testing.T) {
	t.Parallel()

	seed := map[string]string{
		"s1": "package system.authz\nallow := true",
		"a1": "package app.x\np := 1",
		"l1": "package system.log\nmask := []",
		"z1": "package authz.helper\nq := 1",
	}

	tests := []struct {
		note   string
		config string
		want   []string
	}{
		{"default", ``, []string{"a1", "z1"}},
		{"disabled", policyAPIConfig(`[]`, ``), []string{"a1", "l1", "s1", "z1"}},
		{"allowed system.log", policyAPIConfig(``, `["system.log"]`), []string{"a1", "l1", "z1"}},
		{"allowed system.log.mask (longer than the package)", policyAPIConfig(``, `["system.log.mask"]`), []string{"a1", "z1"}},
		{"protected system, authz", policyAPIConfig(`["system", "authz"]`, ``), []string{"a1"}},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			f := newFixtureWithConfig(t, tc.config)
			seedPolicies(t, f, seed)

			f.server.Handler.ServeHTTP(f.recorder, newReqV1(http.MethodGet, "/policies", ""))
			if f.recorder.Code != http.StatusOK {
				t.Fatalf("unexpected status %d: %s", f.recorder.Code, f.recorder.Body)
			}

			var resp struct {
				Result []struct {
					ID string `json:"id"`
				} `json:"result"`
			}
			if err := json.Unmarshal(f.recorder.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range resp.Result {
				got = append(got, p.ID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestPolicyAPIProtectedPackagesAndBundleRoots(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note    string
		config  string
		method  string
		path    string
		body    string
		code    int
		message string
	}{
		{
			note:   "protected: PUT gets fixed message, not the bundle error",
			config: ``,
			method: http.MethodPut, path: "/policies/n1", body: "package system.authz",
			code: http.StatusBadRequest, message: protectedPackageMessage,
		},
		{
			note:   "protected: GET gets fixed message, not the bundle error",
			config: ``,
			method: http.MethodGet, path: "/policies/s1",
			code: http.StatusBadRequest, message: protectedPackageMessage,
		},
		{
			note:   "protected: DELETE gets fixed message, not the bundle error",
			config: ``,
			method: http.MethodDelete, path: "/policies/s1",
			code: http.StatusBadRequest, message: protectedPackageMessage,
		},
		{
			note:   "unprotected: PUT still gets the bundle error",
			config: policyAPIConfig(`[]`, ``),
			method: http.MethodPut, path: "/policies/n1", body: "package system.authz",
			code: http.StatusBadRequest, message: `path system/authz is owned by bundle "b"`,
		},
		{
			note:   "unprotected: DELETE still gets the bundle error",
			config: policyAPIConfig(`[]`, ``),
			method: http.MethodDelete, path: "/policies/s1",
			code: http.StatusBadRequest, message: `path system/authz is owned by bundle "b"`,
		},
		{
			note:   "unprotected: GET is not rejected for bundle ownership",
			config: policyAPIConfig(`[]`, ``),
			method: http.MethodGet, path: "/policies/s1",
			code: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			f := newFixtureWithConfig(t, tc.config)

			txn := storage.NewTransactionOrDie(ctx, f.server.store, storage.WriteParams)
			if err := bundle.WriteManifestToStore(ctx, f.server.store, txn, "b", bundle.Manifest{
				Revision: "r",
				Roots:    &[]string{"system"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.server.store.UpsertPolicy(ctx, txn, "s1", []byte("package system.authz\nallow := true")); err != nil {
				t.Fatal(err)
			}
			if err := f.server.store.Commit(ctx, txn); err != nil {
				t.Fatal(err)
			}

			f.server.Handler.ServeHTTP(f.recorder, newReqV1(tc.method, tc.path, tc.body))
			if f.recorder.Code != tc.code {
				t.Fatalf("expected %d, got %d: %s", tc.code, f.recorder.Code, f.recorder.Body)
			}
			if tc.message != "" {
				var resp struct {
					Message string `json:"message"`
				}
				if err := json.Unmarshal(f.recorder.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if resp.Message != tc.message {
					t.Fatalf("expected message %q, got %q", tc.message, resp.Message)
				}
			}
		})
	}
}

func TestPolicyAPIInvalidConfigFailsStartup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note   string
		config string
	}{
		{"empty entry", policyAPIConfig(`[""]`, ``)},
		{"empty segment", policyAPIConfig(``, `["system..log"]`)},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			store := inmem.New()
			m, err := plugins.New([]byte(tc.config), "test", store)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := New().WithStore(store).WithManager(m).Init(t.Context()); err == nil {
				t.Fatal("expected Init to fail")
			}
		})
	}
}

// A server created without a config gets the default, not "disabled".
func TestPolicyAPIDefaultWithoutInit(t *testing.T) {
	t.Parallel()

	s := New()
	if !s.getPackageMatcher().Protected([]string{"system", "authz"}) {
		t.Fatal("expected system to be protected by default")
	}
}
