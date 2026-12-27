// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27 && !fips140v1.0

package mldsasig

import (
	"crypto/mldsa"
	"fmt"
)

const available = true

func parameters(alg string) (mldsa.Parameters, error) {
	switch alg {
	case MLDSA44:
		return mldsa.MLDSA44(), nil
	case MLDSA65:
		return mldsa.MLDSA65(), nil
	case MLDSA87:
		return mldsa.MLDSA87(), nil
	}
	return mldsa.Parameters{}, fmt.Errorf("%s is not an ML-DSA algorithm", alg)
}

// Sign signs message with key, which must be a *mldsa.PrivateKey of the
// parameter set that alg names.
func Sign(alg string, key any, message []byte) ([]byte, error) {
	params, err := parameters(alg)
	if err != nil {
		return nil, err
	}
	k, ok := key.(*mldsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: expected an ML-DSA private key, got %T", alg, key)
	}
	if k == nil || *k == (mldsa.PrivateKey{}) {
		return nil, fmt.Errorf("%s: nil or uninitialized ML-DSA private key", alg)
	}
	if got := k.PublicKey().Parameters(); got != params {
		return nil, fmt.Errorf("%s: the key is an %s key", alg, got)
	}
	// Use randomized signing to help protect against side-channel and fault
	// attacks. Signing the same bundle twice can produce different signatures.
	return k.Sign(nil, message, nil)
}

// Verify checks signature over message with key, which must be a
// *mldsa.PublicKey of the parameter set that alg names.
func Verify(alg string, key any, message, signature []byte) error {
	params, err := parameters(alg)
	if err != nil {
		return err
	}
	k, ok := key.(*mldsa.PublicKey)
	if !ok {
		return fmt.Errorf("%s: expected an ML-DSA public key, got %T", alg, key)
	}
	if k == nil || *k == (mldsa.PublicKey{}) {
		return fmt.Errorf("%s: nil or uninitialized ML-DSA public key", alg)
	}
	if got := k.Parameters(); got != params {
		return fmt.Errorf("%s: the key is an %s key", alg, got)
	}
	return mldsa.Verify(k, message, signature, nil)
}
