// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package keys

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

func TestParseKeysConfigMLDSA(t *testing.T) {
	_, err := ParseKeysConfig(json.RawMessage(`{"pq": {"key": "pem", "algorithm": "ML-DSA-87"}}`))

	if strings.HasPrefix(runtime.Version(), "go1.26") {
		if err == nil {
			t.Fatal("expected ML-DSA-87 to be rejected when built with Go 1.26")
		}
		return
	}
	if err != nil {
		t.Fatalf("expected ML-DSA-87 to be accepted: %v", err)
	}
}
