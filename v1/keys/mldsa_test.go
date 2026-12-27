// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package keys

import (
	"encoding/json"
	"testing"

	"github.com/open-policy-agent/opa/internal/mldsasig"
)

// The keys config must accept an ML-DSA algorithm only in builds that can sign
// and verify with it. The mldsasig tests pin which builds those are.
func TestParseKeysConfigMLDSA(t *testing.T) {
	for _, alg := range []string{"ML-DSA-44", "ML-DSA-65", "ML-DSA-87"} {
		_, err := ParseKeysConfig(json.RawMessage(`{"pq": {"key": "pem", "algorithm": "` + alg + `"}}`))

		if mldsasig.Supported(alg) {
			if err != nil {
				t.Errorf("expected %s to be accepted: %v", alg, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("expected %s to be rejected in a build without ML-DSA", alg)
		}
	}
}
