// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !go1.27 || fips140v1.0

package mldsasig

import "fmt"

const available = false

func errUnavailable(alg string) error {
	return fmt.Errorf("%s: ML-DSA is not available in this build", alg)
}

// Sign always fails: this build has no ML-DSA implementation.
func Sign(alg string, _ any, _ []byte) ([]byte, error) {
	return nil, errUnavailable(alg)
}

// Verify always fails: this build has no ML-DSA implementation.
func Verify(alg string, _ any, _, _ []byte) error {
	return errUnavailable(alg)
}
