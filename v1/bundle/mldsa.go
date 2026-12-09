// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27

package bundle

import (
	"crypto/mldsa"
	"fmt"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jws"
)

// mldsaAlgorithm signs and verifies bundle signatures with ML-DSA (FIPS 204, RFC 9881).
// jwx v3 has no built-in ML-DSA support, so OPA registers it when built with Go 1.27+,
// which ships crypto/mldsa.
type mldsaAlgorithm struct {
	alg    jwa.SignatureAlgorithm
	params mldsa.Parameters
}

func init() {
	for _, params := range []mldsa.Parameters{mldsa.MLDSA44(), mldsa.MLDSA65(), mldsa.MLDSA87()} {
		m := mldsaAlgorithm{alg: jwa.NewSignatureAlgorithm(params.String()), params: params}
		if err := jws.RegisterSigner(m.alg, m); err != nil {
			panic(fmt.Sprintf("bundle: failed to register %s signer: %v", m.alg, err))
		}
		if err := jws.RegisterVerifier(m.alg, m); err != nil {
			panic(fmt.Sprintf("bundle: failed to register %s verifier: %v", m.alg, err))
		}
	}
}

func (m mldsaAlgorithm) Algorithm() jwa.SignatureAlgorithm {
	return m.alg
}

func (m mldsaAlgorithm) Sign(key any, payload []byte) ([]byte, error) {
	k, ok := key.(*mldsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: expected *mldsa.PrivateKey, got %T", m.alg, key)
	}
	if k.PublicKey().Parameters() != m.params {
		return nil, fmt.Errorf("%s: key is %s", m.alg, k.PublicKey().Parameters())
	}
	return k.Sign(nil, payload, nil)
}

func (m mldsaAlgorithm) Verify(key any, payload, signature []byte) error {
	k, ok := key.(*mldsa.PublicKey)
	if !ok {
		return fmt.Errorf("%s: expected *mldsa.PublicKey, got %T", m.alg, key)
	}
	if k.Parameters() != m.params {
		return fmt.Errorf("%s: key is %s", m.alg, k.Parameters())
	}
	return mldsa.Verify(k, payload, signature, nil)
}
