// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !go1.27 || fips140v1.0

package bundle

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

// Builds without ML-DSA must fail to sign and to verify, never fall back to
// another algorithm.
func TestMLDSABundleSignatureUnsupported(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))

	for _, alg := range []string{"ML-DSA-44", "ML-DSA-65", "ML-DSA-87"} {
		if _, err := GenerateSignedToken(nil, NewSigningConfig(privatePEM, alg, ""), "pq"); err == nil {
			t.Errorf("expected signing with %s to fail in this build", alg)
		}

		token, err := GenerateSignedToken(nil, NewSigningConfig(privatePEM, "RS256", ""), "pq")
		if err != nil {
			t.Fatal(err)
		}
		keys := map[string]*KeyConfig{"pq": {Key: publicPEM, Algorithm: alg}}
		sc := SignaturesConfig{Signatures: []string{token}}
		if _, err := VerifyBundleSignature(sc, NewVerificationConfig(keys, "pq", "", nil)); err == nil {
			t.Errorf("expected verifying with %s to fail in this build", alg)
		}
	}
}
