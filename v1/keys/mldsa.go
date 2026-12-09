// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27

package keys

// ML-DSA needs crypto/mldsa, which ships with Go 1.27.
func init() {
	for _, alg := range []string{"ML-DSA-44", "ML-DSA-65", "ML-DSA-87"} {
		supportedAlgos[alg] = struct{}{}
	}
}
