// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Handlers can only consume bodies the authorizer exposes to the authorization
// policy, or that write handlers read: everything else is closed.
func TestIgnoreBody(t *testing.T) {
	t.Parallel()

	const body = `{"input": {"a": 1}}`

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Write(b) // the test reads the response body
	})
	handler := ignoreBody(next)

	for _, tc := range []struct {
		method string
		want   string
	}{
		{http.MethodPost, body},
		{http.MethodPut, body},
		{http.MethodPatch, body},
		{http.MethodGet, ""},
		{http.MethodDelete, ""},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(tc.method, "/v1/data/test", strings.NewReader(body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Body.String() != tc.want {
				t.Errorf("body: got %q, want %q", rec.Body.String(), tc.want)
			}
		})
	}
}

// A GET request with a body is served like one without: the body never
// reaches the handler. Both the main and the diagnostic handler chain do so.
func TestServerGETBodyIgnored(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	tests := []struct {
		name, path string
		exec       func(req *http.Request, code int, resp string, opts ...executeOpts) error
	}{
		{"main", "/v1/data/test", f.executeRequest},
		{"diagnostic", "/health", f.executeDiagnosticRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodGet, tc.path, strings.NewReader(`{"input": "dropped"}`))
			if err := tc.exec(req, http.StatusOK, `{}`); err != nil {
				t.Fatal(err)
			}
		})
	}
}
