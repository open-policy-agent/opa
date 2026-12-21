// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !go1.27 || fips140v1.0

package mldsasig

import "testing"

func TestUnsupported(t *testing.T) {
	for _, alg := range []string{MLDSA44, MLDSA65, MLDSA87} {
		if !IsAlgorithm(alg) {
			t.Errorf("expected %s to be an ML-DSA algorithm", alg)
		}
		if Supported(alg) {
			t.Errorf("expected %s not to be supported in this build", alg)
		}
		if _, err := Sign(alg, nil, nil); err == nil {
			t.Errorf("expected signing with %s to fail", alg)
		}
		if err := Verify(alg, nil, nil, nil); err == nil {
			t.Errorf("expected verifying with %s to fail", alg)
		}
	}
}
