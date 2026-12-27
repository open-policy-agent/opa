// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build go1.27 && !fips140v1.0

package bundle

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pemKeyPair struct {
	private string
	public  string
}

func newPEMKeyPair(t *testing.T, privateKey, publicKey any) pemKeyPair {
	t.Helper()

	private, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pemKeyPair{
		private: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
		public:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
	}
}

func newMLDSAKeyPair(t *testing.T, params mldsa.Parameters) pemKeyPair {
	t.Helper()

	key, err := mldsa.GenerateKey(params)
	if err != nil {
		t.Fatal(err)
	}
	return newPEMKeyPair(t, key, key.Public())
}

func newRSAKeyPair(t *testing.T) pemKeyPair {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return newPEMKeyPair(t, key, &key.PublicKey)
}

var mldsaTestFiles = []FileInfo{{Name: "/example/example.rego", Hash: "655578028abb7b9006e93aff9dda8620", Algorithm: MD5.String()}}

// signMLDSABundle signs with the key ID "pq".
func signMLDSABundle(t *testing.T, privateKey, alg string) string {
	t.Helper()

	token, err := GenerateSignedToken(mldsaTestFiles, NewSigningConfig(privateKey, alg, ""), "pq")
	if err != nil {
		t.Fatalf("signing with %s: %v", alg, err)
	}
	return token
}

func verifyMLDSABundle(token, publicKey, alg string) (map[string]FileInfo, error) {
	keys := map[string]*KeyConfig{"pq": {Key: publicKey, Algorithm: alg}}
	return VerifyBundleSignature(SignaturesConfig{Signatures: []string{token}}, NewVerificationConfig(keys, "pq", "", nil))
}

// decodeSegment returns the decoded header (0), payload (1) or signature (2) of token.
func decodeSegment(t *testing.T, token string, segment int) []byte {
	t.Helper()

	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[segment])
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// replaceSegment returns token with one segment replaced by the encoding of raw.
func replaceSegment(token string, segment int, raw []byte) string {
	segments := strings.Split(token, ".")
	segments[segment] = base64.RawURLEncoding.EncodeToString(raw)
	return strings.Join(segments, ".")
}

func protectedHeader(t *testing.T, token string) map[string]any {
	t.Helper()

	var header map[string]any
	if err := json.Unmarshal(decodeSegment(t, token, 0), &header); err != nil {
		t.Fatal(err)
	}
	return header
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
			token := signMLDSABundle(t, keys.private, tc.alg)

			header := protectedHeader(t, token)
			if len(header) != 3 || header["alg"] != tc.alg || header["typ"] != "JWT" || header["kid"] != "pq" {
				t.Fatalf("unexpected protected header: %v", header)
			}

			files, err := verifyMLDSABundle(token, keys.public, tc.alg)
			if err != nil {
				t.Fatalf("expected the signature to verify: %v", err)
			}
			if _, ok := files["/example/example.rego"]; !ok {
				t.Fatalf("expected the signed file list to come back, got %v", files)
			}
		})
	}
}

func TestMLDSABundleSignatureRejectsChangedToken(t *testing.T) {
	keys := newMLDSAKeyPair(t, mldsa.MLDSA87())
	token := signMLDSABundle(t, keys.private, "ML-DSA-87")

	// The changed payload stays valid JSON, so only the signature check can reject it.
	payload := string(decodeSegment(t, token, 1))
	changedPayload := strings.Replace(payload, "/example/example.rego", "/example/another.rego", 1)
	if changedPayload == payload {
		t.Fatalf("expected the payload to name the signed file: %s", payload)
	}

	changedSignature := decodeSegment(t, token, 2)
	changedSignature[0] ^= 1

	for name, changed := range map[string]string{
		"payload":   replaceSegment(token, 1, []byte(changedPayload)),
		"signature": replaceSegment(token, 2, changedSignature),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := verifyMLDSABundle(changed, keys.public, "ML-DSA-87")
			if err == nil {
				t.Fatalf("expected a token with a changed %s to fail verification", name)
			}
			if !strings.Contains(err.Error(), "failed to verify JWT signature") {
				t.Fatalf("expected a signature verification error, got: %v", err)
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

// A key must only work with an algorithm of its own family.
func TestMLDSABundleSignatureRejectsAnotherKeyType(t *testing.T) {
	pq := newMLDSAKeyPair(t, mldsa.MLDSA87())
	classic := newRSAKeyPair(t)

	for _, alg := range []string{"RS256", "PS256", "ES256", "ES384", "ES512"} {
		if _, err := GenerateSignedToken(nil, NewSigningConfig(pq.private, alg, ""), ""); err == nil {
			t.Errorf("expected signing with an ML-DSA key under %s to fail", alg)
		}
	}
	if _, err := GenerateSignedToken(nil, NewSigningConfig(classic.private, "ML-DSA-87", ""), ""); err == nil {
		t.Error("expected signing with an RSA key under ML-DSA-87 to fail")
	}

	token := signMLDSABundle(t, pq.private, "ML-DSA-87")
	if _, err := verifyMLDSABundle(token, classic.public, "ML-DSA-87"); err == nil {
		t.Error("expected verifying an ML-DSA-87 signature with an RSA key to fail")
	}
	if _, err := verifyMLDSABundle(token, pq.public, "RS256"); err == nil {
		t.Error("expected verifying an ML-DSA-87 signature under RS256 to fail")
	}
}

// The verifier reads the key ID from its own config, then from the "kid"
// protected header, then from the deprecated "keyid" claim. Custom claims leave
// the "keyid" claim out, so here only the "kid" header can select the key.
func TestMLDSABundleSignatureKeyIDHeaderSelectsKey(t *testing.T) {
	signer := newMLDSAKeyPair(t, mldsa.MLDSA87())
	other := newMLDSAKeyPair(t, mldsa.MLDSA87())

	claimsPath := filepath.Join(t.TempDir(), "claims.json")
	if err := os.WriteFile(claimsPath, []byte(`{"scope": "read"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := GenerateSignedToken(mldsaTestFiles, NewSigningConfig(signer.private, "ML-DSA-87", claimsPath), "pq")
	if err != nil {
		t.Fatal(err)
	}

	if kid := protectedHeader(t, token)["kid"]; kid != "pq" {
		t.Fatalf("expected kid %q in the protected header, got %v", "pq", kid)
	}
	var claims map[string]any
	if err := json.Unmarshal(decodeSegment(t, token, 1), &claims); err != nil {
		t.Fatal(err)
	}
	if _, ok := claims["keyid"]; ok {
		t.Fatalf("expected no keyid claim, so that only the kid header names the key: %v", claims)
	}

	verify := func(pq, another string) error {
		keys := map[string]*KeyConfig{
			"pq":      {Key: pq, Algorithm: "ML-DSA-87", Scope: "read"},
			"another": {Key: another, Algorithm: "ML-DSA-87", Scope: "read"},
		}
		// No key ID in the verification config either.
		_, err := VerifyBundleSignature(SignaturesConfig{Signatures: []string{token}}, NewVerificationConfig(keys, "", "", nil))
		return err
	}

	if err := verify(signer.public, other.public); err != nil {
		t.Fatalf("expected the kid header to select the key: %v", err)
	}
	// The signer's key is configured, but not under the ID that the header names.
	if err := verify(other.public, signer.public); err == nil {
		t.Fatal("expected verification to fail when the kid header names another key")
	}
}

func TestMLDSABundleSignatureOmitsEmptyKeyID(t *testing.T) {
	keys := newMLDSAKeyPair(t, mldsa.MLDSA87())

	token, err := GenerateSignedToken(mldsaTestFiles, NewSigningConfig(keys.private, "ML-DSA-87", ""), "")
	if err != nil {
		t.Fatal(err)
	}
	if kid, ok := protectedHeader(t, token)["kid"]; ok {
		t.Fatalf("expected no kid in the protected header, got %q", kid)
	}

	// The verification config names the key, so the token still verifies.
	if _, err := verifyMLDSABundle(token, keys.public, "ML-DSA-87"); err != nil {
		t.Fatalf("expected the signature to verify: %v", err)
	}
}
