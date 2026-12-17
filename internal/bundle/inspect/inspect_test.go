// Copyright 2021 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package inspect

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/internal/file/archive"
	"github.com/open-policy-agent/opa/v1/ast"
	astJSON "github.com/open-policy-agent/opa/v1/ast/json"
	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/util/test"
)

func TestGenerateBundleInfoWithFileDir(t *testing.T) {
	rootDir := test.TempDir(t, map[string]string{
		"/fuz/data.json":   "[1,2,3]",
		"/fuz/fuz.rego":    "package fuz\np = 1",
		"/data.json":       `{"a": {"b": {"c": [123]}}}`,
		"/a/data.yml":      `foo: 1`,
		"/foo/policy.rego": "package foo\np = 1",
		"/baz/authz.rego":  "package foo\nx = 1",
		"base.rego":        "package bar\nx = 1 { input > 7 }",
		"/.manifest":       `{"roots": ["foo", "bar", "fuz", "baz", "a"], "revision": "rev"}`,
	})

	info, err := File(rootDir, false)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	expectedManifest := bundle.Manifest{
		Revision: "rev",
		Roots:    &[]string{"foo", "bar", "fuz", "baz", "a"},
	}

	if !info.Manifest.Equal(expectedManifest) {
		t.Fatalf("expected manifest %v, but got: %v", expectedManifest, info.Manifest)
	}

	expectedNamespaces := map[string][]string{
		"data":     {filepath.Join(rootDir, "data.json")},
		"data.a":   {filepath.Join(rootDir, "a", "data.yml")}, // data.yml is listed like data.yaml/data.json
		"data.bar": {filepath.Join(rootDir, "base.rego")},
		"data.foo": {filepath.Join(rootDir, "baz", "authz.rego"), filepath.Join(rootDir, "foo", "policy.rego")},
		"data.fuz": {filepath.Join(rootDir, "fuz", "fuz.rego"), filepath.Join(rootDir, "fuz", "data.json")},
	}

	if !maps.EqualFunc(info.Namespaces, expectedNamespaces, slices.Equal) {
		t.Fatalf("expected namespaces %v, but got %v", expectedNamespaces, info.Namespaces)
	}

	builtinNames := make([]string, 0, len(info.Required.Builtins))
	for _, bi := range info.Required.Builtins {
		builtinNames = append(builtinNames, bi.Name)
	}

	expBuiltinNames := []string{"eq", "gt"}
	if !slices.Equal(expBuiltinNames, builtinNames) {
		t.Fatalf("expected builtin names to be %v but got %v", expBuiltinNames, builtinNames)
	}
}

func TestGenerateBundleInfoWithHugeDeclaredFileSize(t *testing.T) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "data.json", Mode: 0o644, Typeflag: tar.TypeReg, Size: 1 << 62}); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	bundleFile := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(bundleFile, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := File(bundleFile, false)
	if err == nil || !strings.Contains(err.Error(), "exceeds configured size_limit_bytes") {
		t.Fatalf("expected size limit error, got %v", err)
	}
}

func TestBundleInfoHasAnnotationLocationDataSet(t *testing.T) {
	files := map[string]string{
		"/fuz/fuz.rego": `# METADATA
# title: My package
package fuz

p = 1`,
	}

	rootDir := test.TempDir(t, files)
	info, err := File(rootDir, true)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if got, exp := len(info.Annotations), 1; got != exp {
		t.Fatalf("expected %d annotation, but got: %d", exp, got)
	}

	astJSON.SetOptions(astJSON.Options{
		MarshalOptions: astJSON.MarshalOptions{
			IncludeLocation: astJSON.NodeToggle{
				AnnotationsRef: true,
			},
		},
	})
	defer astJSON.SetOptions(astJSON.Defaults())

	bs, err := json.Marshal(info.Annotations[0])
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	exp := fmt.Sprintf(`"location":{"file":"%s/fuz/fuz.rego","row":3,"col":1}`, rootDir)

	if got := string(bs); !strings.Contains(got, exp) {
		t.Fatalf("expected to find %q in %q", exp, got)
	}
}

func TestGenerateBundleInfoWithFile(t *testing.T) {
	mod := "package b.c\np=1"
	bundleFile := filepath.Join(t.TempDir(), "bundle.tar.gz")

	f, err := os.Create(bundleFile)
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	b := &bundle.Bundle{
		Manifest: bundle.Manifest{
			Roots:    &[]string{"a", "b/c"},
			Revision: "123",
		},
		Data: map[string]any{
			"a": map[string]any{
				"b": []int{4, 5, 6},
			},
		},
		Modules: []bundle.ModuleFile{
			{
				URL:    path.Join(bundleFile, "policy.rego"),
				Path:   "/policy.rego",
				Raw:    []byte(mod),
				Parsed: ast.MustParseModule(mod),
			},
		},
	}

	err = bundle.Write(f, *b)
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}
	err = f.Close()
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	info, err := File(bundleFile, false)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if !info.Manifest.Equal(b.Manifest) {
		t.Fatalf("expected manifest %v, but got: %v", b.Manifest, info.Manifest)
	}

	expectedNamespaces := map[string][]string{
		"data":     {"/data.json"},
		"data.b.c": {"/policy.rego"},
	}

	if !maps.EqualFunc(info.Namespaces, expectedNamespaces, slices.Equal) {
		t.Fatalf("expected namespaces %v, but got %v", expectedNamespaces, info.Namespaces)
	}
}

func TestGenerateBundleInfoWithBundleTarGz(t *testing.T) {
	signedTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvbyJ9.eyJmaWxlcyI6W3sibmFtZSI6Ii5tYW5pZmVzdCIsImhhc2giOiI1MDdhMmMzOGExNDQxZGI1OGQyY2I4Nzk4MmM0MmFhOTFhNDM0MmVmNDIyYTZiNTQyZWRkZWJlZWY2ZjA0MTJmIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiI0MmNmZTY3NjhiNTdiYjVmNzUwM2MxNjVjMjhkZDA3YWM1YjgxMzU1NGViYzg1MGYyY2MzNTg0M2U3MTM3YjFkIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6Imh0dHAvcG9saWN5L3BvbGljeS5yZWdvIiwiaGFzaCI6ImE2MTVlZWFlZTIxZGU1MTc5ZGUwODBkZThjMzA1MmM4ZGE5MDExMzg0MDZiYTcxYzM4YzAzMjg0NWY3ZDU0ZjQiLCJhbGdvcml0aG0iOiJTSEEtMjU2In1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJrZXlpZCI6ImZvbyIsInNjb3BlIjoid3JpdGUifQ.grzWHYvyVS6LfWy0oiFTEJThKooOAwic8sexYaflzOM`

	files := [][2]string{
		{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
		{"/.manifest", `{"revision": "quickbrownfaux", "metadata": {"foo": "bar"}, "wasm": [{"entrypoint": "http/example/authz/allow", "module": "/policy.wasm"}, {"entrypoint": "http/example/foo/allow", "module": "/example/policy.wasm"}]}`},
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/a/b/d/data.json", "true"},
		{"/a/b/y/data.yaml", `foo: 1`},
		{"/a/b/y/foo.rego", `package a.b.y`},
		{"/example/example.rego", `package example`},
		{"/example/policy.wasm", `modules-compiled-as-wasm-binary`},
		{"/policy.wasm", `modules-compiled-as-wasm-binary`},
		{"/data.json", `{"x": {"y": true}, "a": {"b": {"z": true}}}`},
	}

	buf := archive.MustWriteTarGz(files)
	bundleFile := filepath.Join(t.TempDir(), "bundle.tar.gz")

	out, err := os.Create(bundleFile)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	_, err = out.Write(buf.Bytes())
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	info, err := File(bundleFile, false)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	metadata := map[string]any{"foo": "bar"}
	wasmResolvers := []bundle.WasmResolver{{
		Entrypoint: "http/example/authz/allow",
		Module:     "/policy.wasm",
	}, {
		Entrypoint: "http/example/foo/allow",
		Module:     "/example/policy.wasm"},
	}

	expectedManifest := bundle.Manifest{
		Revision:      "quickbrownfaux",
		WasmResolvers: wasmResolvers,
		Metadata:      metadata,
	}

	if !info.Manifest.Equal(expectedManifest) {
		t.Fatalf("expected manifest %v, but got: %v", expectedManifest, info.Manifest)
	}

	expectedNamespaces := map[string][]string{
		"data.example":                  {"/example/example.rego"},
		"data":                          {"/data.json"},
		"data.a.b.c":                    {"/a/b/c/data.json"},
		"data.a.b.d":                    {"/a/b/d/data.json"},
		"data.a.b.y":                    {"/a/b/y/foo.rego", "/a/b/y/data.yaml"},
		"data.http.example.authz.allow": {"/policy.wasm"},
		"data.http.example.foo.allow":   {"/example/policy.wasm"},
	}

	if !maps.EqualFunc(info.Namespaces, expectedNamespaces, slices.Equal) {
		t.Fatalf("expected namespaces %v, but got %v", expectedNamespaces, info.Namespaces)
	}

	expectedWasmModules := make([]map[string]any, 0, 2)
	expectedWasmModule1 := map[string]any{
		"path":        "/example/policy.wasm",
		"url":         filepath.Join(bundleFile, "example", "policy.wasm"),
		"entrypoints": []string{"data.http.example.foo.allow"},
	}

	expectedWasmModule2 := map[string]any{
		"path":        "/policy.wasm",
		"url":         filepath.Join(bundleFile, "policy.wasm"),
		"entrypoints": []string{"data.http.example.authz.allow"},
	}

	expectedWasmModules = append(expectedWasmModules, expectedWasmModule1, expectedWasmModule2)
	if !wasmModulesEqual(info.WasmModules, expectedWasmModules) {
		t.Fatalf("expected wasm modules %v, but got %v", expectedWasmModules, info.WasmModules)
	}

	expectedSign := bundle.SignaturesConfig{Signatures: []string{signedTokenHS256}}
	if info.Signatures.Plugin != "" || !slices.Equal(info.Signatures.Signatures, expectedSign.Signatures) {
		t.Fatalf("expected signatures %v, but got %v", expectedSign, info.Signatures)
	}
}

func wasmModulesEqual(a, b []map[string]any) bool {
	for i := range a {
		am, bm := a[i], b[i]
		if am["path"] != bm["path"] || am["url"] != bm["url"] {
			return false
		}

		if !slices.Equal(am["entrypoints"].([]string), bm["entrypoints"].([]string)) {
			return false
		}
	}
	return len(a) == len(b)
}

func TestBundleInfoCompiledRules(t *testing.T) {
	var src strings.Builder
	src.WriteString("package authz\n\n")
	for i := range 12 {
		fmt.Fprintf(&src, "allow if input.user == \"user-%d\"\n", i)
	}
	b := bundle.Bundle{
		Data:     map[string]any{},
		Manifest: bundle.Manifest{Roots: &[]string{"authz"}},
		Modules:  []bundle.ModuleFile{{Path: "/authz.rego", URL: "/authz.rego", Raw: []byte(src.String())}},
	}
	if err := b.CompileRules(nil, nil); err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, b bundle.Bundle) string {
		t.Helper()
		var buf bytes.Buffer
		if err := bundle.Write(&buf, b); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(t.TempDir(), "bundle.tar.gz")
		if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	changed := b
	changed.Modules = []bundle.ModuleFile{{Path: "/authz.rego", URL: "/authz.rego", Raw: bytes.Replace(b.Modules[0].Raw, []byte(`"user-3"`), []byte(`"user-33"`), 1)}}
	plain := b
	plain.CompiledRules = nil

	for _, tc := range []struct {
		note   string
		bundle bundle.Bundle
		exp    *CompiledRules
	}{
		{note: "used", bundle: b, exp: &CompiledRules{RuleSets: 1, Rules: 12}},
		{note: "source changed", bundle: changed, exp: &CompiledRules{Unused: "compiled rules: /authz.rego isn't the module they were compiled from"}},
		{note: "none", bundle: plain},
	} {
		t.Run(tc.note, func(t *testing.T) {
			info, err := FileForRegoVersion(ast.RegoV1, write(t, tc.bundle), false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.exp == nil && info.CompiledRules != nil || tc.exp != nil && (info.CompiledRules == nil || *info.CompiledRules != *tc.exp) {
				t.Errorf("expected %+v, got %+v", tc.exp, info.CompiledRules)
			}
		})
	}
}
