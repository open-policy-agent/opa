// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27

package bundle

import (
	"crypto/mldsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
)

type mldsaKeyPair struct {
	private string
	public  string
}

func newMLDSAKeyPair(t *testing.T, params mldsa.Parameters) mldsaKeyPair {
	t.Helper()

	key, err := mldsa.GenerateKey(params)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return mldsaKeyPair{
		private: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
		public:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
	}
}

func signMLDSABundle(t *testing.T, privateKey, alg string) SignaturesConfig {
	t.Helper()

	files := []FileInfo{{Name: "/example/example.rego", Hash: "655578028abb7b9006e93aff9dda8620", Algorithm: MD5.String()}}
	token, err := GenerateSignedToken(files, NewSigningConfig(privateKey, alg, ""), "")
	if err != nil {
		t.Fatalf("signing with %s: %v", alg, err)
	}
	return SignaturesConfig{Signatures: []string{token}}
}

func verifyMLDSABundle(sc SignaturesConfig, publicKey, alg string) (map[string]FileInfo, error) {
	keys := map[string]*KeyConfig{"pq": {Key: publicKey, Algorithm: alg}}
	return VerifyBundleSignature(sc, NewVerificationConfig(keys, "pq", "", nil))
}

func TestMLDSABundleSignatureRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		alg    string
		params mldsa.Parameters
	}{
		{"ML-DSA-44", mldsa.MLDSA44()},
		{"ML-DSA-65", mldsa.MLDSA65()},
		{"ML-DSA-87", mldsa.MLDSA87()},
	} {
		t.Run(tc.alg, func(t *testing.T) {
			keys := newMLDSAKeyPair(t, tc.params)

			files, err := verifyMLDSABundle(signMLDSABundle(t, keys.private, tc.alg), keys.public, tc.alg)
			if err != nil {
				t.Fatalf("expected the signature to verify: %v", err)
			}
			if _, ok := files["/example/example.rego"]; !ok {
				t.Fatalf("expected the signed file list to come back, got %v", files)
			}
		})
	}
}

func TestMLDSABundleSignatureRejectsAnotherKey(t *testing.T) {
	signer := newMLDSAKeyPair(t, mldsa.MLDSA87())
	other := newMLDSAKeyPair(t, mldsa.MLDSA87())

	if _, err := verifyMLDSABundle(signMLDSABundle(t, signer.private, "ML-DSA-87"), other.public, "ML-DSA-87"); err == nil {
		t.Fatal("expected verification with another ML-DSA-87 key to fail")
	}
}

func TestMLDSABundleSignatureRejectsAnotherParameterSet(t *testing.T) {
	keys := newMLDSAKeyPair(t, mldsa.MLDSA44())

	if _, err := GenerateSignedToken(nil, NewSigningConfig(keys.private, "ML-DSA-87", ""), ""); err == nil {
		t.Fatal("expected signing with an ML-DSA-44 key under ML-DSA-87 to fail")
	}
	if _, err := verifyMLDSABundle(signMLDSABundle(t, keys.private, "ML-DSA-44"), keys.public, "ML-DSA-87"); err == nil {
		t.Fatal("expected an ML-DSA-44 signature to fail verification under ML-DSA-87")
	}
}

func TestMLDSABundleSignatureCarriesKeyID(t *testing.T) {
	keys := newMLDSAKeyPair(t, mldsa.MLDSA87())

	files := []FileInfo{{Name: "/example/example.rego", Hash: "655578028abb7b9006e93aff9dda8620", Algorithm: MD5.String()}}
	token, err := GenerateSignedToken(files, NewSigningConfig(keys.private, "ML-DSA-87", ""), "pq")
	if err != nil {
		t.Fatal(err)
	}

	header, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[0])
	if err != nil {
		t.Fatal(err)
	}
	var protected struct {
		KeyID string `json:"kid"`
	}
	if err := json.Unmarshal(header, &protected); err != nil {
		t.Fatal(err)
	}
	if protected.KeyID != "pq" {
		t.Fatalf("expected kid %q in the protected header, got %q", "pq", protected.KeyID)
	}

	// No key ID in the verification config, so the verifier must find the key from the token.
	bvc := NewVerificationConfig(map[string]*KeyConfig{"pq": {Key: keys.public, Algorithm: "ML-DSA-87"}}, "", "", nil)
	if _, err := VerifyBundleSignature(SignaturesConfig{Signatures: []string{token}}, bvc); err != nil {
		t.Fatalf("expected the kid from the token header to select the key: %v", err)
	}
}
