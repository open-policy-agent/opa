// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package rest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/keys"
)

func TestNewRejectsMLDSASigningKey(t *testing.T) {
	for _, alg := range []string{"ML-DSA-44", "ML-DSA-65", "ML-DSA-87"} {
		config := fmt.Sprintf(`{
			"name": "foo",
			"url": "http://localhost",
			"credentials": {
				"oauth2": {
					"grant_type": %q,
					"signing_key": "pq",
					"token_url": "https://localhost",
					"scopes": ["profile", "opa"],
					"additional_claims": {"aud": "test-audience", "iss": "test-issuer"}
				}
			}
		}`, grantTypeJwtBearer)
		ks := map[string]*keys.Config{"pq": {PrivateKey: "-----BEGIN PRIVATE KEY-----", Algorithm: alg}}

		_, err := New([]byte(config), ks)
		if err == nil {
			t.Fatalf("expected a REST client configured with a %s signing key to be rejected", alg)
		}
		if !strings.Contains(err.Error(), alg+" signing keys are only supported for bundle signing") {
			t.Fatalf("expected an ML-DSA bundle-signing-only error, got: %v", err)
		}
	}
}

func TestNewAcceptsNonMLDSASigningKey(t *testing.T) {
	config := fmt.Sprintf(`{
		"name": "foo",
		"url": "http://localhost",
		"credentials": {
			"oauth2": {
				"grant_type": %q,
				"signing_key": "rs",
				"token_url": "https://localhost",
				"scopes": ["profile", "opa"]
			}
		}
	}`, grantTypeJwtBearer)
	ks := map[string]*keys.Config{"rs": {PrivateKey: "-----BEGIN PRIVATE KEY-----", Algorithm: "RS256"}}

	if _, err := New([]byte(config), ks); err != nil {
		t.Fatalf("expected a REST client configured with an RS256 signing key to be accepted, got: %v", err)
	}
}

func TestNewIgnoresMLDSAKeyNotReferencedByOAuth2(t *testing.T) {
	config := fmt.Sprintf(`{
		"name": "foo",
		"url": "http://localhost",
		"credentials": {
			"oauth2": {
				"grant_type": %q,
				"signing_key": "rs",
				"token_url": "https://localhost"
			}
		}
	}`, grantTypeJwtBearer)
	ks := map[string]*keys.Config{
		"rs": {PrivateKey: "-----BEGIN PRIVATE KEY-----", Algorithm: "RS256"},
		"pq": {PrivateKey: "-----BEGIN PRIVATE KEY-----", Algorithm: "ML-DSA-44"},
	}

	if _, err := New([]byte(config), ks); err != nil {
		t.Fatalf("expected an unreferenced ML-DSA key to be ignored, got: %v", err)
	}
}
