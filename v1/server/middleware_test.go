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

	const body = `{"input": "dropped"}`

	f := newFixture(t, func(s *Server) { s.WithMetrics(echoBodyMetrics{}) })

	for _, chain := range []struct {
		name    string
		handler http.Handler
	}{
		{"main", f.server.Handler},
		{"diagnostic", f.server.DiagnosticHandler},
	} {
		for _, tc := range []struct {
			method string
			want   string
		}{
			{http.MethodPost, body},
			{http.MethodGet, ""},
			{http.MethodDelete, ""},
		} {
			t.Run(chain.name+"/"+tc.method, func(t *testing.T) {
				t.Parallel()

				req := httptest.NewRequest(tc.method, "/echo", strings.NewReader(body))
				rec := httptest.NewRecorder()
				chain.handler.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
					t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body.String(), http.StatusOK, tc.want)
				}
			})
		}
	}
}

// echoBodyMetrics registers a handler that echoes the request body. A metrics
// provider is the only way to put a handler on both the main and the
// diagnostic router.
type echoBodyMetrics struct{}

func (echoBodyMetrics) RegisterEndpoints(registrar func(path, method string, handler http.Handler)) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	})
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		registrar("/echo", method, echo)
	}
}

func (echoBodyMetrics) InstrumentHandler(h http.Handler, _ string) http.Handler {
	return h
}
