// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package mldsasig signs and verifies with ML-DSA (FIPS 204), under the JOSE
// algorithm names from RFC 9881.
//
// ML-DSA needs crypto/mldsa, which ships with Go 1.27 and is not part of the
// FIPS 140-3 Go Cryptographic Module v1.0.0. Builds without it still compile
// this package: Supported reports false, and Sign and Verify return an error.
// Callers that accept an algorithm name from configuration must check
// Supported, so that a build that cannot use ML-DSA rejects it up front.
package mldsasig

const (
	MLDSA44 = "ML-DSA-44"
	MLDSA65 = "ML-DSA-65"
	MLDSA87 = "ML-DSA-87"
)

// IsAlgorithm reports whether alg names an ML-DSA parameter set, whether or
// not this build can use it.
func IsAlgorithm(alg string) bool {
	switch alg {
	case MLDSA44, MLDSA65, MLDSA87:
		return true
	}
	return false
}

// Supported reports whether this build can sign and verify with alg.
func Supported(alg string) bool {
	return available && IsAlgorithm(alg)
}
