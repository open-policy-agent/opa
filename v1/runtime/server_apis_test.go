// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package runtime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerAPIsDisabled(t *testing.T) {
	requests := []struct {
		method, path, body string
		enabled, disabled  int
	}{
		{http.MethodGet, "/v1/policies", "", http.StatusOK, http.StatusForbidden},
		{http.MethodPut, "/v1/data/x", "1", http.StatusNoContent, http.StatusForbidden},
		{http.MethodGet, "/v1/query?q=true", "", http.StatusOK, http.StatusForbidden},
		{http.MethodPost, "/v1/compile", `{"query": "true"}`, http.StatusOK, http.StatusForbidden},
		{http.MethodGet, "/v1/config", "", http.StatusOK, http.StatusForbidden},
		{http.MethodGet, "/v1/status", "", http.StatusInternalServerError, http.StatusForbidden}, // no status plugin
		{http.MethodGet, "/", "", http.StatusOK, http.StatusForbidden},
		{http.MethodGet, "/v1/data?metrics", "", http.StatusOK, http.StatusBadRequest},
		{http.MethodGet, "/metrics", "", http.StatusOK, http.StatusNotFound},
		{http.MethodGet, "/v1/data", "", http.StatusOK, http.StatusOK},
	}

	for _, disabled := range []bool{false, true} {
		params := NewParams()
		params.Addrs = &[]string{"localhost:0"}
		params.DisablePolicyAPI = disabled
		params.DisableDataWriteAPI = disabled
		params.DisableQueryAPI = disabled
		params.DisablePartialEvalAPI = disabled
		params.DisableConfigAPI = disabled
		params.DisableStatusAPI = disabled
		params.DisableIndexPage = disabled
		params.DisableDebugParams = disabled
		params.DisableMainMetrics = disabled
		rt, err := NewRuntime(t.Context(), params)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := rt.buildServer(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		for _, r := range requests {
			want := r.enabled
			if disabled {
				want = r.disabled
			}
			rec := httptest.NewRecorder()
			srv.Handler.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, strings.NewReader(r.body)))
			if rec.Code != want {
				t.Errorf("disabled=%v: %s %s: got %d, want %d: %s", disabled, r.method, r.path, rec.Code, want, rec.Body.String())
			}
		}

		rec := httptest.NewRecorder()
		srv.DiagnosticHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("disabled=%v: diagnostic /metrics: got %d, want 200", disabled, rec.Code)
		}
	}
}
