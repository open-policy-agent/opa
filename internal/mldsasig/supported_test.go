// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27 && !fips140v1.0

package mldsasig

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"testing"
)

func TestSupported(t *testing.T) {
	for _, alg := range []string{MLDSA44, MLDSA65, MLDSA87} {
		if !IsAlgorithm(alg) || !Supported(alg) {
			t.Errorf("expected %s to be supported", alg)
		}
	}
	for _, alg := range []string{"", "RS256", "ML-DSA-88", "ml-dsa-87"} {
		if IsAlgorithm(alg) || Supported(alg) {
			t.Errorf("expected %q not to be an ML-DSA algorithm", alg)
		}
	}
}

func TestSignVerify(t *testing.T) {
	message := []byte("message")

	for _, tc := range []struct {
		alg    string
		params mldsa.Parameters
	}{
		{MLDSA44, mldsa.MLDSA44()},
		{MLDSA65, mldsa.MLDSA65()},
		{MLDSA87, mldsa.MLDSA87()},
	} {
		t.Run(tc.alg, func(t *testing.T) {
			key, err := mldsa.GenerateKey(tc.params)
			if err != nil {
				t.Fatal(err)
			}
			signature, err := Sign(tc.alg, key, message)
			if err != nil {
				t.Fatal(err)
			}
			if err := Verify(tc.alg, key.PublicKey(), message, signature); err != nil {
				t.Fatalf("expected the signature to verify: %v", err)
			}
			if err := Verify(tc.alg, key.PublicKey(), []byte("another message"), signature); err == nil {
				t.Fatal("expected verification of another message to fail")
			}
			signature[0] ^= 1
			if err := Verify(tc.alg, key.PublicKey(), message, signature); err == nil {
				t.Fatal("expected verification of a changed signature to fail")
			}
		})
	}
}

func TestRejectsKeyOfAnotherParameterSet(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Sign(MLDSA87, key, []byte("message")); err == nil {
		t.Fatal("expected signing with an ML-DSA-44 key under ML-DSA-87 to fail")
	}
	signature, err := Sign(MLDSA44, key, []byte("message"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(MLDSA87, key.PublicKey(), []byte("message"), signature); err == nil {
		t.Fatal("expected verifying with an ML-DSA-44 key under ML-DSA-87 to fail")
	}
}

func TestRejectsUninitializedKeys(t *testing.T) {
	for _, key := range []*mldsa.PrivateKey{nil, {}} {
		if _, err := Sign(MLDSA44, key, []byte("message")); err == nil {
			t.Error("expected signing with a nil or zero private key to fail")
		}
	}
	for _, key := range []*mldsa.PublicKey{nil, {}} {
		if err := Verify(MLDSA44, key, []byte("message"), nil); err == nil {
			t.Error("expected verification with a nil or zero public key to fail")
		}
	}
}

func TestRejectsKeyOfAnotherType(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Sign(MLDSA87, key, []byte("message")); err == nil {
		t.Fatal("expected signing with an RSA key to fail")
	}
	if err := Verify(MLDSA87, &key.PublicKey, []byte("message"), nil); err == nil {
		t.Fatal("expected verifying with an RSA key to fail")
	}
}

func TestRejectsAnotherAlgorithm(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Sign("RS256", key, []byte("message")); err == nil {
		t.Fatal("expected signing under RS256 to fail")
	}
	if err := Verify("RS256", key.PublicKey(), []byte("message"), nil); err == nil {
		t.Fatal("expected verifying under RS256 to fail")
	}
}
