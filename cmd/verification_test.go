package cmd

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/bundle"
)

// writeSignatureTestBundle writes a bundle tarball at <dir>/bundle.tar.gz, signed
// with HS256/"secret" under key id keyID when signed is true, and returns its path.
func writeSignatureTestBundle(t *testing.T, dir string, signed bool, keyID string) string {
	t.Helper()

	mod := `package test

p := 7`

	bundleFile := filepath.Join(dir, "bundle.tar.gz")

	b := bundle.Bundle{
		Manifest: bundle.Manifest{Roots: &[]string{"test"}, Revision: "123"},
		Data:     map[string]any{},
		Modules: []bundle.ModuleFile{
			{
				URL:    path.Join(bundleFile, "policy.rego"),
				Path:   "/policy.rego",
				Raw:    []byte(mod),
				Parsed: ast.MustParseModule(mod),
			},
		},
	}

	if signed {
		if err := b.GenerateSignature(bundle.NewSigningConfig("secret", "HS256", ""), keyID, true); err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
	}

	f, err := os.Create(bundleFile)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if err := bundle.Write(f, b); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	return bundleFile
}

// TestBuildVerifiesInputBundleSignature covers `opa build -b --verification-key`,
// which verifies its *input* bundle before recompiling it.
func TestBuildVerifiesInputBundleSignature(t *testing.T) {
	tests := []struct {
		note     string
		signed   bool
		pubKeyID string
		expErr   string
	}{
		{
			// the documented CLI default: --verification-key-id defaults to "default"
			note:     "default key id rejects unsigned bundle",
			pubKeyID: defaultPublicKeyID,
			expErr:   "bundle missing .signatures.json file",
		},
		{
			note:     "empty key id rejects unsigned bundle",
			pubKeyID: "",
			expErr:   "bundle missing .signatures.json file",
		},
		{
			note:     "default key id accepts signed bundle",
			signed:   true,
			pubKeyID: defaultPublicKeyID,
		},
		// Note: there is no "empty key id accepts signed bundle" case. Signing
		// requires a non-empty key id, and an empty --verification-key-id cannot
		// resolve any JWT `kid`, so that flag value can only ever fail open on an
		// unsigned bundle, and it can never verify a real signature.
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			root := t.TempDir()
			bundleFile := writeSignatureTestBundle(t, root, tc.signed, tc.pubKeyID)

			params := newBuildParams()
			params.bundleMode = true
			params.outputFile = filepath.Join(root, "out.tar.gz")
			params.pubKey = "secret"
			params.pubKeyID = tc.pubKeyID
			params.algorithm = "HS256"

			err := dobuild(params, []string{bundleFile})

			if tc.expErr == "" {
				if err != nil {
					t.Fatalf("Unexpected error: %v", err)
				}
				return
			}

			if err == nil {
				t.Fatal("Expected error but got nil")
			}
			if !strings.Contains(err.Error(), tc.expErr) {
				t.Fatalf("Expected error to contain %q but got %v", tc.expErr, err)
			}
		})
	}
}

// TestInitRuntimeVerifiesBundleSignature covers `opa run -b --verification-key`.
func TestInitRuntimeVerifiesBundleSignature(t *testing.T) {
	tests := []struct {
		note       string
		signed     bool
		pubKeyID   string
		skipVerify bool
		expErr     string
	}{
		{
			note:     "default key id rejects unsigned bundle",
			pubKeyID: defaultPublicKeyID,
			expErr:   "bundle missing .signatures.json file",
		},
		{
			note:     "empty key id rejects unsigned bundle",
			pubKeyID: "",
			expErr:   "bundle missing .signatures.json file",
		},
		{
			note:     "default key id accepts signed bundle",
			signed:   true,
			pubKeyID: defaultPublicKeyID,
		},
		{
			note:       "skip verify accepts unsigned bundle",
			pubKeyID:   defaultPublicKeyID,
			skipVerify: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			root := t.TempDir()
			bundleFile := writeSignatureTestBundle(t, root, tc.signed, tc.pubKeyID)

			params := newTestRunParams()
			params.serverMode = false
			params.rt.BundleMode = true
			params.pubKey = "secret"
			params.pubKeyID = tc.pubKeyID
			params.algorithm = "HS256"
			params.skipBundleVerify = tc.skipVerify

			_, err := initRuntime(t.Context(), params, []string{bundleFile}, false)

			if tc.expErr == "" {
				if err != nil {
					t.Fatalf("Unexpected error: %v", err)
				}
				return
			}

			if err == nil {
				t.Fatal("Expected error but got nil")
			}
			if !strings.Contains(err.Error(), tc.expErr) {
				t.Fatalf("Expected error to contain %q but got %v", tc.expErr, err)
			}
		})
	}
}

// TestEvalVerifiesBundleSignature covers `opa eval -b --verification-key`.
func TestEvalVerifiesBundleSignature(t *testing.T) {
	tests := []struct {
		note     string
		signed   bool
		tampered bool
		pubKey   string
		optimize int
		expErr   string
	}{
		{
			note:   "no key accepts unsigned bundle, as before",
			pubKey: "",
		},
		{
			note:   "no key accepts signed bundle without verifying it, as before",
			signed: true,
			pubKey: "",
		},
		{
			note:   "key rejects unsigned bundle",
			pubKey: "secret",
			expErr: "bundle missing .signatures.json file",
		},
		{
			note:   "key accepts signed bundle",
			signed: true,
			pubKey: "secret",
		},
		{
			note:   "wrong key rejects signed bundle",
			signed: true,
			pubKey: "not-the-secret",
			expErr: "failed to verify JWT signature",
		},
		{
			note:     "no key accepts signed bundle changed after signing, as before",
			signed:   true,
			tampered: true,
			pubKey:   "",
		},
		{
			note:     "key rejects signed bundle changed after signing",
			signed:   true,
			tampered: true,
			pubKey:   "secret",
			expErr:   "digest mismatch",
		},
		{
			note:     "optimized: no key rejects signed bundle, as before",
			signed:   true,
			pubKey:   "",
			optimize: 1,
			expErr:   "verification key not provided",
		},
		{
			note:     "optimized: key accepts signed bundle",
			signed:   true,
			pubKey:   "secret",
			optimize: 1,
		},
		{
			note:     "optimized: key rejects unsigned bundle",
			pubKey:   "secret",
			optimize: 1,
			expErr:   "bundle missing .signatures.json file",
		},
		{
			note:     "optimized: wrong key rejects signed bundle",
			signed:   true,
			pubKey:   "not-the-secret",
			optimize: 1,
			expErr:   "failed to verify JWT signature",
		},
		{
			note:     "optimized: key rejects signed bundle changed after signing",
			signed:   true,
			tampered: true,
			pubKey:   "secret",
			optimize: 1,
			expErr:   "digest mismatch",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			bundleFile := writeSignatureTestBundle(t, t.TempDir(), tc.signed, defaultPublicKeyID)
			if tc.tampered {
				changeSignedTestBundle(t, bundleFile)
			}

			params := newEvalCommandParams()
			if err := params.bundlePaths.Set(bundleFile); err != nil {
				t.Fatal(err)
			}
			params.pubKey = tc.pubKey
			params.pubKeyID = defaultPublicKeyID
			params.algorithm = "HS256"
			if tc.optimize > 0 {
				params.optimizationLevel = tc.optimize
				params.entrypoints = newrepeatedStringFlag([]string{"test/p"})
			}
			if err := validateEvalParams(&params, []string{"data.test.p"}); err != nil {
				t.Fatalf("Unexpected validation error: %v", err)
			}

			var buf bytes.Buffer
			defined, err := eval([]string{"data.test.p"}, params, &buf, nil)

			if tc.expErr == "" {
				if err != nil || !defined {
					t.Fatalf("Expected a defined result, got defined=%v, err=%v, output: %s", defined, err, buf.String())
				}
				return
			}

			if err == nil {
				t.Fatalf("Expected error but got nil, output: %s", buf.String())
			}
			if msg := err.Error() + buf.String(); !strings.Contains(msg, tc.expErr) {
				t.Fatalf("Expected error to contain %q but got %v, output: %s", tc.expErr, err, buf.String())
			}
		})
	}
}

// changeSignedTestBundle rewrites the policy in the bundle at bundleFile, keeping
// its signature, so that the policy no longer matches the digest that was signed.
func changeSignedTestBundle(t *testing.T, bundleFile string) {
	t.Helper()

	f, err := os.Open(bundleFile)
	if err != nil {
		t.Fatal(err)
	}
	bvc, err := buildVerificationConfig("secret", defaultPublicKeyID, "HS256", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bundle.NewReader(f).WithBundleVerificationConfig(bvc).Read()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}

	mod := "package test\n\np := 8"
	b.Modules[0].Raw = []byte(mod)
	b.Modules[0].Parsed = ast.MustParseModule(mod)

	var buf bytes.Buffer
	if err := bundle.Write(&buf, b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundleFile, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEvalVerificationKeyRequiresBundle(t *testing.T) {
	params := newEvalCommandParams()
	params.dataPaths = newrepeatedStringFlag([]string{"x.rego"})
	params.pubKey = "secret"

	err := validateEvalParams(&params, []string{"data"})
	if err == nil {
		t.Fatal("Expected error but got nil")
	}
	if exp := "enable bundle mode (ie. --bundle) to verify bundle files or directories"; err.Error() != exp {
		t.Fatalf("Expected error %q but got %q", exp, err.Error())
	}
}
