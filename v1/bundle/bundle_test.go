// Copyright 2018 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/open-policy-agent/opa/internal/file/archive"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/loader/filter"
	"github.com/open-policy-agent/opa/v1/util/test"
)

func TestManifestAddRoot(t *testing.T) {
	m := Manifest{Roots: &[]string{}}
	m.AddRoot("x/y")
	m.AddRoot("y/z")
	exp, act := stringSet{"x/y": struct{}{}, "y/z": struct{}{}}, m.rootSet()
	if !act.Equal(exp) {
		t.Fatalf("expected roots to be %v, got %v", exp, act)
	}
}

func TestManifestEqual(t *testing.T) {
	var m Manifest
	var n Manifest

	assertEqual := func() {
		t.Helper()
		if !m.Equal(n) {
			t.Fatal("expected manifests to be equal")
		}
	}

	assertNotEqual := func() {
		t.Helper()
		if m.Equal(n) {
			t.Fatal("expected manifests to be different")
		}
	}

	assertEqual()

	n.Revision = "xxx"
	assertNotEqual()

	m.Revision = "xxx"
	assertEqual()

	n.WasmResolvers = append(n.WasmResolvers, WasmResolver{})
	assertNotEqual()

	m.WasmResolvers = append(m.WasmResolvers, WasmResolver{})
	assertEqual()

	n.WasmResolvers[0].Module = "yyy"
	assertNotEqual()

	m.WasmResolvers[0].Module = "yyy"
	assertEqual()

	n.Metadata = map[string]any{
		"foo": "bar",
	}
	assertNotEqual()

	m.Metadata = map[string]any{
		"foo": "bar",
	}
	assertEqual()

	// rego-version

	n.RegoVersion = new(1)
	assertNotEqual()

	m.RegoVersion = new(0)
	assertNotEqual()

	m.RegoVersion = new(1)
	assertEqual()

	n.FileRegoVersions = map[string]int{
		"foo": 1,
	}
	assertNotEqual()

	m.FileRegoVersions = map[string]int{
		"foo": 1,
	}
	assertEqual()

	n.FileRegoVersions["*/bar"] = 0
	assertNotEqual()

	m.FileRegoVersions["*/bar"] = 0
	assertEqual()

	n.Generated = true
	assertNotEqual()

	m.Generated = true
	assertEqual()

	n.Compiled = true
	assertNotEqual()

	m.Compiled = true
	assertEqual()
}

func TestBundleRegoVersion(t *testing.T) {
	b := Bundle{}

	if b.Manifest.RegoVersion != nil {
		t.Fatal("expected nil")
	}

	// No rego-version set, expect default
	if b.RegoVersion(ast.RegoV0) != ast.RegoV0 {
		t.Fatal("expected v0")
	}
	if b.RegoVersion(ast.RegoV1) != ast.RegoV1 {
		t.Fatal("expected v1")
	}

	// Set rego-version to v0
	b.SetRegoVersion(ast.RegoV0)

	if b.Manifest.RegoVersion == nil || *b.Manifest.RegoVersion != 0 {
		t.Fatal("expected v0")
	}

	if b.RegoVersion(ast.RegoV1) != ast.RegoV0 {
		t.Fatal("expected v0")
	}

	// Set rego-version to v1
	b.SetRegoVersion(ast.RegoV1)

	if b.Manifest.RegoVersion == nil || *b.Manifest.RegoVersion != 1 {
		t.Fatal("expected v1")
	}

	if b.RegoVersion(ast.RegoV0) != ast.RegoV1 {
		t.Fatal("expected v1")
	}

	// Set rego-version to v0-compat1
	b.SetRegoVersion(ast.RegoV0CompatV1)

	if b.Manifest.RegoVersion == nil || *b.Manifest.RegoVersion != 0 {
		t.Fatal("expected v0")
	}

	if b.RegoVersion(ast.RegoV1) != ast.RegoV0 {
		t.Fatal("expected v0")
	}

	// Set rego-version to v2
	b.SetRegoVersion(ast.RegoV2)

	if b.Manifest.RegoVersion == nil || *b.Manifest.RegoVersion != 2 {
		t.Fatal("expected v2")
	}

	if b.RegoVersion(ast.RegoV1) != ast.RegoV2 {
		t.Fatal("expected v2")
	}

	// An unknown rego-version falls back to the default
	unknown := 3
	b.Manifest.RegoVersion = &unknown

	if b.RegoVersion(ast.RegoV1) != ast.RegoV1 {
		t.Fatal("expected v1")
	}
}

func TestManifestRegoVersionForFile(t *testing.T) {
	tests := []struct {
		note             string
		regoVersion      *int
		fileRegoVersions map[string]int
		exp              ast.RegoVersion
		expErr           string
	}{
		{note: "undefined", exp: ast.RegoUndefined},
		{note: "v0", regoVersion: new(0), exp: ast.RegoV0},
		{note: "v1", regoVersion: new(1), exp: ast.RegoV1},
		{note: "v2", regoVersion: new(2), exp: ast.RegoV2},
		{note: "per-file v2", regoVersion: new(1), fileRegoVersions: map[string]int{"/test.rego": 2}, exp: ast.RegoV2},
		{note: "unknown", regoVersion: new(3), exp: ast.RegoUndefined, expErr: "unknown bundle rego-version 3 for file '/test.rego'"},
		{note: "per-file unknown", fileRegoVersions: map[string]int{"/test.rego": -1}, exp: ast.RegoUndefined, expErr: "unknown bundle rego-version -1 for file '/test.rego'"},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			m := Manifest{RegoVersion: tc.regoVersion, FileRegoVersions: tc.fileRegoVersions}

			v, err := m.RegoVersionForFile("/test.rego")
			if v != tc.exp {
				t.Errorf("expected %v, got %v", tc.exp, v)
			}
			if tc.expErr == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tc.expErr != "" && (err == nil || err.Error() != tc.expErr) {
				t.Errorf("expected error %q, got %v", tc.expErr, err)
			}
		})
	}
}

func TestRead_UnknownRegoVersion(t *testing.T) {
	tests := []struct {
		note     string
		manifest string
		module   bool
		expErr   string
	}{
		{
			note:     "rego_version",
			manifest: `{"roots": [""], "rego_version": 3}`,
			expErr:   "manifest has unknown rego-version 3",
		},
		{
			note:     "rego_version, with module",
			manifest: `{"roots": [""], "rego_version": 3}`,
			module:   true,
			expErr:   "unknown bundle rego-version 3 for file '/test.rego'",
		},
		{
			note:     "file_rego_versions",
			manifest: `{"roots": [""], "file_rego_versions": {"/other.rego": 3}}`,
			expErr:   "manifest has unknown rego-version 3 for file '/other.rego'",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			files := [][2]string{{"/.manifest", tc.manifest}}
			if tc.module {
				files = append(files, [2]string{"test.rego", "package example"})
			}

			_, err := NewCustomReader(NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")).Read()
			if err == nil || !strings.Contains(err.Error(), tc.expErr) {
				t.Fatalf("expected error containing %q, got %v", tc.expErr, err)
			}
		})
	}
}

// TestManifestNumericRegoVersionForFileGlobSemantics pins how the
// file_rego_versions patterns are matched against module paths. The patterns
// are compiled without separators, so '*' crosses '/' -- but a wildcard still
// never stands in for a literal of the pattern, so a pattern with a '/*/'
// segment requires both slashes to be present in the path.
func TestManifestNumericRegoVersionForFileGlobSemantics(t *testing.T) {
	tests := []struct {
		note    string
		pattern string
		path    string
		want    bool
	}{
		{
			note:    "wildcard crosses the separator",
			pattern: "/example/*.rego",
			path:    "/example/authz/policy.rego",
			want:    true,
		},
		{
			note:    "wildcard does not stand in for a literal of the pattern",
			pattern: "/example/*/policy.rego",
			path:    "/example/policy.rego",
			want:    false,
		},
		{
			note:    "wildcard between literals",
			pattern: "/example/*/policy.rego",
			path:    "/example/authz/policy.rego",
			want:    true,
		},
		{
			note:    "super wildcard does not stand in for a literal either",
			pattern: "/example/**/policy.rego",
			path:    "/example/policy.rego",
			want:    false,
		},
		{
			note:    "leading wildcard matches the empty string",
			pattern: "*/policy.rego",
			path:    "/policy.rego",
			want:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			m := Manifest{FileRegoVersions: map[string]int{tc.pattern: 0}}

			got, err := m.numericRegoVersionForFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}

			// A nil version means no pattern matched: RegoVersion is unset, so
			// the resolver has nothing to fall back to.
			if matched := got != nil; matched != tc.want {
				t.Errorf("pattern %q against %q: expected match=%v, got %v",
					tc.pattern, tc.path, tc.want, matched)
			}
		})
	}
}

// TestManifestNumericRegoVersionForFileInvalidPattern ensures a malformed
// pattern is reported rather than silently ignored. Note that gobwas/glob
// v0.2.3 accepted "{a,b" and "a\\"; v1.0.0 rejects both.
func TestManifestNumericRegoVersionForFileInvalidPattern(t *testing.T) {
	for _, pattern := range []string{"{a,b", `a\`, "[]"} {
		t.Run(pattern, func(t *testing.T) {
			m := Manifest{FileRegoVersions: map[string]int{pattern: 0}}

			if _, err := m.numericRegoVersionForFile("/example/policy.rego"); err == nil {
				t.Fatalf("expected error for pattern %q", pattern)
			} else if exp := "failed to compile glob pattern " + pattern; !strings.HasPrefix(err.Error(), exp) {
				t.Errorf("expected error starting with %q, got %q", exp, err.Error())
			}
		})
	}
}

// TestManifestNumericRegoVersionForFileDeterministic is a regression test
// that ensures that resolving a file's rego-version is stable across
// invocations when multiple patterns match the same path.
//
// The resolution for overlapping patterns is documented as undefined, but
// it should not vary from run to run for the same manifest.
//
// We test this by loading up several overlapping patterns, and resolving
// the file rego-versions multiple times. If there is any non-determinism
// in how patterns are selected, this test should surface it.
func TestManifestNumericRegoVersionForFileDeterministic(t *testing.T) {
	const path = "/example/policy.rego"

	// Every pattern matches path; the version value identifies which pattern
	// the resolver selected. (glob.Compile is called without separators, so
	// '*' crosses '/'.) numericRegoVersionForFile does not validate the
	// version range, so distinct ints are fine for probing which pattern won.
	patterns := map[string]int{
		"**":                0,
		"*":                 1,
		"/**":               2,
		"/example/**":       3,
		"/example/*":        4,
		"/example/*.rego":   5,
		"**/policy.rego":    6,
		"/example/policy.*": 7,
	}

	var first *int
	for i := range 64 {
		// Fresh manifest each iteration so the resolver runs afresh.
		m := Manifest{FileRegoVersions: maps.Clone(patterns)}
		got, err := m.numericRegoVersionForFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatalf("iteration %d: expected a match, got nil", i)
		}
		if first == nil {
			first = got
		} else if *got != *first {
			t.Fatalf("rego-version for %q is not stable across runs: got %d and %d (overlapping-pattern resolution must be deterministic)", path, *first, *got)
		}
	}

	// Check and make sure lexical sorting is in place for patterns.
	if want := patterns[slices.Min(slices.Collect(maps.Keys(patterns)))]; first == nil || *first != want {
		t.Fatalf("expected lexically-first matching pattern to win (version %d), got %v", want, first)
	}
}

func TestRead(t *testing.T) {
	for _, useMemoryFS := range []bool{false, true} {
		testReadBundle(t, "", useMemoryFS)
	}
}

func TestReadWithBaseDir(t *testing.T) {
	for _, useMemoryFS := range []bool{false, true} {
		testReadBundle(t, "/foo/bar", useMemoryFS)
	}
}

func TestReadWithBaseDirUnqualifiedWasmResolver(t *testing.T) {
	files := [][2]string{
		{"/authz/allow/policy.wasm", "wasm-module"},
		{"/.manifest", `{"wasm":[{"entrypoint": "authz/allow", "module": "/authz/allow/policy.wasm"}]}`},
	}

	loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "/foo/bar")
	b, err := NewCustomReader(loader).WithBaseDir("/foo/bar").Read()
	if err != nil {
		t.Fatal(err)
	}

	// Wasm paths are bundle-relative, so the resolver matches without rewriting.
	exp := "/authz/allow/policy.wasm"
	if len(b.WasmModules) != 1 || b.WasmModules[0].Path != exp || b.WasmModules[0].URL != "/foo/bar"+exp {
		t.Fatalf("expected wasm module at %q, got %+v", exp, b.WasmModules)
	}
	if got := b.Manifest.WasmResolvers[0].Module; got != exp {
		t.Fatalf("expected resolver module %q, got %q", exp, got)
	}
	if len(b.WasmModules[0].Entrypoints) != 1 {
		t.Fatalf("expected entrypoint injected, got %v", b.WasmModules[0].Entrypoints)
	}
}

func TestFormatModulesWithOptions(t *testing.T) {
	tests := []struct {
		note        string
		regoVersion ast.RegoVersion
		module      string
		preserve    bool
		exp         string
	}{
		{
			note:        "v0, preserved",
			regoVersion: ast.RegoV0,
			module: `package a
				p[x] { x := 1 }`,
			preserve: true,
			exp: `package a

p[x] {
	x := 1
}
`,
		},
		{
			note:        "v0 with rego.v1, preserved",
			regoVersion: ast.RegoV0,
			module: `package a
				import rego.v1
				p contains x if { x := 1 }`,
			preserve: true,
			exp: `package a

import rego.v1

p contains x if x := 1
`,
		},
		{
			// Parsed as v0v1 without an import; preserving the version adds it.
			note:        "v0v1 parser option, preserved",
			regoVersion: ast.RegoV0CompatV1,
			module: `package a
				p := 1`,
			preserve: true,
			exp: `package a

import rego.v1

p := 1
`,
		},
		{
			note:        "v1, preserved",
			regoVersion: ast.RegoV1,
			module: `package a
				p contains x if { x := 1 }`,
			preserve: true,
			exp: `package a

p contains x if x := 1
`,
		},
		{
			note:        "v1 with rego.v2, preserved",
			regoVersion: ast.RegoV1,
			module: `package a
				import rego.v2
				p if { input.a or input.b }`,
			preserve: true,
			exp: `package a

import rego.v2

p if input.a or input.b
`,
		},
		{
			note:        "v2, preserved",
			regoVersion: ast.RegoV2,
			module: `package a
				p if { input.a or input.b }`,
			preserve: true,
			exp: `package a

p if input.a or input.b
`,
		},
		{
			note:        "v2, formatted for v1",
			regoVersion: ast.RegoV2,
			module: `package a
				p if { input.a or input.b }`,
			exp: `package a

import future.keywords.or

p if input.a or input.b
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			parsed := ast.MustParseModuleWithOpts(tc.module, ast.ParserOptions{RegoVersion: tc.regoVersion})
			b := Bundle{Modules: []ModuleFile{{URL: "a.rego", Path: "a.rego", Raw: []byte(tc.module), Parsed: parsed}}}

			if err := b.FormatModulesWithOptions(BundleFormatOptions{RegoVersion: ast.RegoV1, PreserveModuleRegoVersion: tc.preserve}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if act := string(b.Modules[0].Raw); act != tc.exp {
				t.Fatalf("expected:\n\n%s\n\ngot:\n\n%s", tc.exp, act)
			}
		})
	}
}

func TestRead_DefaultRegoVersion(t *testing.T) {
	tests := []struct {
		note    string
		module  string
		expErrs []string
	}{
		{
			note: "v0",
			module: `package example

p[x] {
	x := "a"
}`,
			expErrs: []string{
				"test.rego:3: rego_parse_error: `if` keyword is required before rule body",
				"test.rego:3: rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note: "rego.v1 import",
			module: `package example
import rego.v1

p contains x if {
	x := "a"
}`,
		},
		{
			note: "v1", // v1 is the default rego-version
			module: `package example

p contains x if {
	x := "a"
}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			module := tc.module
			files := [][2]string{
				{"test.rego", module},
			}

			buf := archive.MustWriteTarGz(files)
			loader := NewTarballLoaderWithBaseURL(buf, "")
			br := NewCustomReader(loader)

			bundle, err := br.Read()

			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatalf("Expected error(s):\n\n%v\n\nbut got nil", tc.expErrs)
				}

				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("Expected error:\n\n%s\n\nbut got:\n\n%s", expErr, err)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("Unexpected error: %s", err)
				}

				if len(bundle.Modules) != 1 {
					t.Fatalf("expected 1 module but got %d", len(bundle.Modules))
				}
			}
		})
	}
}

func TestRead_LogicalKeywords(t *testing.T) {
	v1Module := `package example
		import future.keywords.and
		import future.keywords.or

		allow if {
			input.user == "alice" or (input.role == "admin" and input.verified)
		}`

	v0Module := `package example
		import future.keywords.and
		import future.keywords.or

		allow {
			input.user == "alice" or (input.role == "admin" and input.verified)
		}`

	v2Module := `package example

		allow if {
			input.user == "alice" or (input.role == "admin" and input.verified)
		}`

	v2ImportModule := `package example
		import rego.v2

		allow if {
			input.user == "alice" or (input.role == "admin" and input.verified)
		}`

	tests := []struct {
		note         string
		files        [][2]string
		regoVersion  ast.RegoVersion
		capabilities *ast.Capabilities
		expErrs      []string
	}{
		{
			note:  "per-keyword imports",
			files: [][2]string{{"test.rego", v1Module}},
		},
		{
			note: "wildcard future.keywords import",
			files: [][2]string{{"test.rego", `package example
				import future.keywords

				allow if {
					input.user == "alice" or (input.role == "admin" and input.verified)
				}`},
			},
		},
		{
			note: "no import",
			files: [][2]string{{"test.rego", `package example

				allow if {
					input.user == "alice" or input.role == "admin"
				}`},
			},
			expErrs: []string{"test.rego:4: rego_parse_error: unexpected identifier token"},
		},
		{
			note: "v0 bundle manifest",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 0}`},
				{"test.rego", v0Module},
			},
		},
		{
			note: "v0 bundle manifest, rego.v1 import",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 0}`},
				{"test.rego", `package example
					import future.keywords.and
					import future.keywords.or
					import rego.v1

					allow if {
						input.user == "alice" or (input.role == "admin" and input.verified)
					}`,
				},
			},
		},
		{
			note: "per-file rego version",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 1, "file_rego_versions": {"/test.rego": 0}}`},
				{"test.rego", v0Module},
			},
		},
		{
			note:        "v0 reader rego-version",
			files:       [][2]string{{"test.rego", v0Module}},
			regoVersion: ast.RegoV0,
		},
		{
			note: "v2 bundle manifest",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 2}`},
				{"test.rego", v2Module},
			},
		},
		{
			note: "v2 bundle manifest, rego.v2 import",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 2}`},
				{"test.rego", v2ImportModule},
			},
		},
		{
			note: "per-file rego version 2",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 1, "file_rego_versions": {"/test.rego": 2}}`},
				{"test.rego", v2Module},
			},
		},
		{
			note:        "v2 reader rego-version",
			files:       [][2]string{{"test.rego", v2Module}},
			regoVersion: ast.RegoV2,
		},
		{
			note:         "capabilities without and/or",
			files:        [][2]string{{"test.rego", v1Module}},
			capabilities: capabilitiesWithoutFutureKeywords(t, "and", "or"),
			expErrs:      []string{"rego_parse_error: unexpected keyword, must be one of [contains every if in not]"},
		},
		{
			note:  "rego.v2 import",
			files: [][2]string{{"test.rego", v2ImportModule}},
		},
		{
			note: "v0 bundle manifest, rego.v2 import",
			files: [][2]string{
				{"/.manifest", `{"roots": [""], "rego_version": 0}`},
				{"test.rego", v2ImportModule},
			},
		},
		{
			note:        "v0 reader rego-version, rego.v2 import",
			files:       [][2]string{{"test.rego", v2ImportModule}},
			regoVersion: ast.RegoV0,
		},
		{
			// rego.v2 activates its keywords whatever the capabilities advertise.
			note:         "capabilities without and/or, rego.v2 import",
			files:        [][2]string{{"test.rego", v2ImportModule}},
			capabilities: capabilitiesWithoutFutureKeywords(t, "and", "or"),
		},
		{
			note:         "capabilities without rego_v2_import",
			files:        [][2]string{{"test.rego", v2ImportModule}},
			capabilities: capabilitiesWithoutFeatures(t, ast.FeatureRegoV2Import, ast.FeatureRegoV2),
			expErrs:      []string{"test.rego:2: rego_parse_error: invalid import, `rego.v2` is not supported by current capabilities"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz(tc.files)
			br := NewCustomReader(NewTarballLoaderWithBaseURL(buf, ""))

			if tc.regoVersion != ast.RegoUndefined {
				br = br.WithRegoVersion(tc.regoVersion)
			}
			if tc.capabilities != nil {
				br = br.WithCapabilities(tc.capabilities)
			}

			bundle, err := br.Read()

			if len(tc.expErrs) > 0 {
				if err == nil {
					t.Fatalf("Expected error(s):\n\n%v\n\nbut got nil", tc.expErrs)
				}
				for _, expErr := range tc.expErrs {
					if !strings.Contains(err.Error(), expErr) {
						t.Fatalf("Expected error:\n\n%s\n\nbut got:\n\n%s", expErr, err)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("Unexpected error: %s", err)
			}
			if len(bundle.Modules) != 1 {
				t.Fatalf("expected 1 module but got %d", len(bundle.Modules))
			}

			// The keywords must survive as logical nodes, not be parsed as
			// something else that happens to be valid.
			var ands, ors int
			ast.WalkExprs(bundle.Modules[0].Parsed, func(e *ast.Expr) bool {
				switch {
				case e.IsAnd():
					ands++
				case e.IsOr():
					ors++
				}
				return false
			})
			if ands != 1 || ors != 1 {
				t.Fatalf("expected 1 and-expression and 1 or-expression, got %d and %d in:\n\n%v",
					ands, ors, bundle.Modules[0].Parsed)
			}
		})
	}
}

func capabilitiesWithoutFeatures(tb testing.TB, features ...string) *ast.Capabilities {
	tb.Helper()

	caps := ast.CapabilitiesForThisVersion()
	caps.Features = slices.DeleteFunc(caps.Features, func(f string) bool {
		return slices.Contains(features, f)
	})

	return caps
}

func capabilitiesWithoutFutureKeywords(tb testing.TB, kws ...string) *ast.Capabilities {
	tb.Helper()

	caps := ast.CapabilitiesForThisVersion()
	caps.FutureKeywords = slices.DeleteFunc(caps.FutureKeywords, func(kw string) bool {
		return slices.Contains(kws, kw)
	})

	return caps
}

type templateStringCapabilityCase struct {
	note        string
	module      string
	regoVersion ast.RegoVersion
	caps        *ast.Capabilities
	expErr      string
}

// templateStringCapabilityCases are shared by the reader and activation tests.
// The rego_v2 feature implies template_strings for v2 modules only.
func templateStringCapabilityCases() []templateStringCapabilityCase {
	const (
		module = `package test
						p := $"foo {input.x}"`
		importMod = `package test
						import rego.v2
						p := $"foo {input.x}"`
		errMessage = "template strings are not supported by current capabilities"
	)

	caps := func(v ast.RegoVersion, without ...string) *ast.Capabilities {
		c := ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(v))
		c.Features = slices.DeleteFunc(c.Features, func(f string) bool {
			return slices.Contains(without, f)
		})
		return c
	}

	return []templateStringCapabilityCase{
		{
			note:        "v1 module, v1 capabilities",
			module:      module,
			regoVersion: ast.RegoV1,
			caps:        caps(ast.RegoV1),
		},
		{
			note:        "v1 module, v1 capabilities without template_strings",
			module:      module,
			regoVersion: ast.RegoV1,
			caps:        caps(ast.RegoV1, ast.FeatureTemplateStrings),
			expErr:      errMessage,
		},
		{
			note:        "v1 module, v0 capabilities",
			module:      module,
			regoVersion: ast.RegoV1,
			caps:        caps(ast.RegoV0),
			expErr:      errMessage,
		},
		{
			note:        "v2 module, v2 capabilities",
			module:      module,
			regoVersion: ast.RegoV2,
			caps:        caps(ast.RegoV2),
		},
		{
			note:        "v2 module, v1 capabilities without template_strings",
			module:      module,
			regoVersion: ast.RegoV2,
			caps:        caps(ast.RegoV1, ast.FeatureTemplateStrings),
		},
		{
			note:        "v2 module, v0 capabilities",
			module:      module,
			regoVersion: ast.RegoV2,
			caps:        caps(ast.RegoV0),
		},
		{
			note:        "v2 module, v0 capabilities without rego_v2",
			module:      module,
			regoVersion: ast.RegoV2,
			caps:        caps(ast.RegoV0, ast.FeatureRegoV2),
			expErr:      "rego_v2 feature required",
		},
		{
			note:        "v0 module, rego.v2 import, v0 capabilities",
			module:      importMod,
			regoVersion: ast.RegoV0,
			caps:        caps(ast.RegoV0),
			expErr:      errMessage,
		},
	}
}

// TestReaderTemplateStringCapabilities asserts that the reader parses template
// strings only where the capabilities, or the rego_v2 feature for v2 modules, allow it.
func TestReaderTemplateStringCapabilities(t *testing.T) {
	for _, tc := range templateStringCapabilityCases() {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz([][2]string{{"test.rego", tc.module}})
			_, err := NewCustomReader(NewTarballLoaderWithBaseURL(buf, "")).
				WithRegoVersion(tc.regoVersion).
				WithCapabilities(tc.caps).
				Read()

			if tc.expErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %s", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.expErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.expErr, err)
			}
		})
	}
}

func TestReadWithSizeLimit(t *testing.T) {

	buf := archive.MustWriteTarGz([][2]string{
		{"data.json", `"foo"`},
	})

	loader := NewTarballLoaderWithBaseURL(buf, "")
	br := NewCustomReader(loader).WithSizeLimitBytes(4)

	_, err := br.Read()
	if err == nil || err.Error() != "bundle file 'data.json' size (5 bytes) exceeded max size (4 bytes)" {
		t.Fatal("expected error but got:", err)
	}

	buf = archive.MustWriteTarGz([][2]string{
		{".signatures.json", `"foo"`},
	})

	loader = NewTarballLoaderWithBaseURL(buf, "")
	br = NewCustomReader(loader).WithSizeLimitBytes(4)

	_, err = br.Read()
	if err == nil || err.Error() != "bundle file '.signatures.json' size (5 bytes) exceeded max size (4 bytes)" {
		t.Fatal("expected error but got:", err)
	}
}

func TestReadBundleInLazyMode(t *testing.T) {
	files := [][2]string{
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/a/b/d/data.json", "true"},
		{"/a/b/y/data.yaml", `foo: 1`},
		{"/example/example.rego", `package example`},
		{"/data.json", `{"x": {"y": true}, "a": {"b": {"z": true}}}`},
		{"/.manifest", `{"revision": "foo", "roots": ["example"]}`}, // data is outside roots but validation skipped in lazy mode
	}

	buf := archive.MustWriteTarGz(files)
	loader := NewTarballLoaderWithBaseURL(buf, "")
	br := NewCustomReader(loader).WithLazyLoadingMode(true)

	bundle, err := br.Read()
	if err != nil {
		t.Fatal(err)
	}

	if len(bundle.Data) != 0 {
		t.Fatal("expected the bundle object to contain no data")
	}

	if len(bundle.Raw) == 0 {
		t.Fatal("raw bundle bytes not set on bundle object")
	}
}

func TestReadWithBundleEtag(t *testing.T) {

	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
	}

	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).WithBundleEtag("foo").Read()
	if err != nil {
		t.Fatal(err)
	}

	if bundle.Etag != "foo" {
		t.Fatalf("Expected bundle etag foo but got %v\n", bundle.Etag)
	}
}

func testReadBundle(t *testing.T, baseDir string, useMemoryFS bool) {
	module := `package example`
	if useMemoryFS && baseDir == "" {
		baseDir = "."
	}

	modulePath := "/example/example.rego"
	if baseDir != "" {
		modulePath = filepath.Join(baseDir, modulePath)
	}

	legacyWasmModulePath := "/policy.wasm"
	if baseDir != "" {
		legacyWasmModulePath = filepath.Join(baseDir, legacyWasmModulePath)
	}

	// Resolver module values and wasm Paths are bundle-relative. URLs keep baseDir.
	wasmResolverPath := "/authz/allow/policy.wasm"
	fullWasmResolverPath := filepath.Join(baseDir, wasmResolverPath)
	if baseDir == "" {
		fullWasmResolverPath = wasmResolverPath
	}

	files := [][2]string{
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/a/b/d/data.json", "true"},
		{"/a/b/y/data.yaml", `foo: 1`},
		{"/a/b/g/data.yml", "1"},
		{"/example/example.rego", `package example`},
		{"/policy.wasm", `legacy-wasm-module`},
		{wasmResolverPath, `wasm-module`},
		{"/data.json", `{"x": {"y": true}, "a": {"b": {"z": true}}}`},
		{"/.manifest", fmt.Sprintf(`{"wasm":[{"entrypoint": "authz/allow", "module": "%s"}]}`, wasmResolverPath)},
	}

	buf := archive.MustWriteTarGz(files)
	var loader DirectoryLoader
	if useMemoryFS {
		fsys := make(fstest.MapFS, 1)
		fsys["test.tar"] = &fstest.MapFile{Data: buf.Bytes()}
		fh, err := fsys.Open("test.tar")
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}
		loader = NewTarballLoaderWithBaseURL(fh, baseDir)
	} else {
		loader = NewTarballLoaderWithBaseURL(buf, baseDir)
	}
	br := NewCustomReader(loader).WithBaseDir(baseDir)

	bundle, err := br.Read()
	if err != nil {
		t.Fatal(err)
	}

	expManifest := Manifest{}
	expManifest.Init()
	expManifest.WasmResolvers = []WasmResolver{
		{
			Entrypoint: "authz/allow",
			Module:     wasmResolverPath,
		},
	}

	exp := Bundle{
		Manifest: expManifest,
		Data: map[string]any{
			"a": map[string]any{
				"b": map[string]any{
					"c": []any{json.Number("1"), json.Number("2"), json.Number("3")},
					"d": true,
					"g": json.Number("1"),
					"y": map[string]any{
						"foo": json.Number("1"),
					},
					"z": true,
				},
			},
			"x": map[string]any{
				"y": true,
			},
		},
		Modules: []ModuleFile{
			{
				URL:    modulePath,
				Path:   modulePath,
				Parsed: ast.MustParseModule(module),
				Raw:    []byte(module),
			},
		},
		WasmModules: []WasmModuleFile{
			{
				URL:  legacyWasmModulePath,
				Path: "/policy.wasm",
				Raw:  []byte(`legacy-wasm-module`),
			},
			{
				URL:         fullWasmResolverPath,
				Path:        wasmResolverPath,
				Raw:         []byte("wasm-module"),
				Entrypoints: []ast.Ref{ast.MustParseRef("data.authz.allow")},
			},
		},
	}

	if !exp.Equal(bundle) {
		t.Fatalf("\nExp: %+v\nGot: %+v", exp, bundle)
	}
}

func TestReadWithManifest(t *testing.T) {
	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
	}
	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).Read()
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Manifest.Revision != "quickbrownfaux" {
		t.Fatalf("Unexpected manifest.revision value: %v", bundle.Manifest.Revision)
	}
}

func TestReadRejectsDuplicateManifests(t *testing.T) {
	pbBytes, err := marshalManifestProto(&Manifest{Revision: "from-proto"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		note  string
		files [][2]string
	}{
		{
			note: "json + proto manifest",
			files: [][2]string{
				{"/.manifest", `{"revision": "from-json"}`},
				{"/.manifest.pb", string(pbBytes)},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz(tc.files)
			_, err := NewReader(buf).Read()
			if err == nil {
				t.Fatal("expected error for duplicate manifests, got nil")
			}
			if !strings.Contains(err.Error(), "multiple manifest files") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestManifestMetadata(t *testing.T) {
	files := [][2]string{
		{"/.manifest", `{
			"metadata": {
				"foo": {
					"version": "1.0.0"
				}
			}
		}`},
	}
	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).Read()
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Manifest.Metadata["foo"] == nil {
		t.Fatal("Unexpected nil metadata key")
	}
	data, ok := bundle.Manifest.Metadata["foo"].(map[string]any)
	if !ok {
		t.Fatal("Unexpected structure in metadata")
	}
	if data["version"] != "1.0.0" {
		t.Fatalf("Unexpected metadata value: %v", data["version"])
	}
}

func TestReadWithManifestInData(t *testing.T) {
	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
	}
	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).IncludeManifestInData(true).Read()
	if err != nil {
		t.Fatal(err)
	}

	system := bundle.Data["system"].(map[string]any)
	b := system["bundle"].(map[string]any)
	m := b["manifest"].(map[string]any)

	if m["revision"] != "quickbrownfaux" {
		t.Fatalf("Unexpected manifest.revision value: %v. Expected: %v", m["revision"], "quickbrownfaux")
	}
}

func TestReadWithSignaturesSkipVerify(t *testing.T) {
	signedBadTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJmaWxlcyI6W3sibmFtZSI6Ii5tYW5pZmVzdCIsImhhc2giOiI2MDdhMmMzOGExNDQxZGI1OGQyY2I4Nzk4MmM0MmFhOTFhNDM0MmVmNDIyYTZiNTQyZWRkZWJlZWY2ZjA0MTJmIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiI0MmNmZTY3NjhiNTdiYjVmNzUwM2MxNjVjMjhkZDA3YWM1YjgxMzU1NGViYzg1MGYyY2MzNTg0M2U3MTM3YjFkIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6Imh0dHAvcG9saWN5L3BvbGljeS5yZWdvIiwiaGFzaCI6ImE2MTVlZWFlZTIxZGU1MTc5ZGUwODBkZThjMzA1MmM4ZGE5MDExMzg0MDZiYTcxYzM4YzAzMjg0NWY3ZDU0ZjQiLCJhbGdvcml0aG0iOiJTSEEtMjU2In1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJrZXlpZCI6ImZvbyIsInNjb3BlIjoid3JpdGUifQ.sQTuw9tBp6DvvQG-MXSxTzJA3hSnKYxjX5fnxiR22JA`

	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
		{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedBadTokenHS256)},
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/http/policy/policy.rego", `package example`},
	}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil)

	buf := archive.MustWriteTarGz(files)

	loader := NewTarballLoaderWithBaseURL(buf, "/foo/bar")
	reader := NewCustomReader(loader).WithBaseDir("/foo/bar").WithBundleVerificationConfig(vc).WithSkipBundleVerification(true)
	_, err := reader.Read()
	if err != nil {
		t.Fatalf("Unexpected error %v", err)
	}
}

func TestReadWithSignatures(t *testing.T) {

	signedTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvbyJ9.eyJmaWxlcyI6W3sibmFtZSI6Ii5tYW5pZmVzdCIsImhhc2giOiI1MDdhMmMzOGExNDQxZGI1OGQyY2I4Nzk4MmM0MmFhOTFhNDM0MmVmNDIyYTZiNTQyZWRkZWJlZWY2ZjA0MTJmIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiI0MmNmZTY3NjhiNTdiYjVmNzUwM2MxNjVjMjhkZDA3YWM1YjgxMzU1NGViYzg1MGYyY2MzNTg0M2U3MTM3YjFkIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6Imh0dHAvcG9saWN5L3BvbGljeS5yZWdvIiwiaGFzaCI6ImE2MTVlZWFlZTIxZGU1MTc5ZGUwODBkZThjMzA1MmM4ZGE5MDExMzg0MDZiYTcxYzM4YzAzMjg0NWY3ZDU0ZjQiLCJhbGdvcml0aG0iOiJTSEEtMjU2In1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJrZXlpZCI6ImZvbyIsInNjb3BlIjoid3JpdGUifQ.grzWHYvyVS6LfWy0oiFTEJThKooOAwic8sexYaflzOM`
	otherSignedTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvbyJ9.eyJmaWxlcyI6W3sibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiJmOWNhYzA3MTQ3MDVkMjBkMWEyMDg4MDE4NWNkZWQ2ZTBmNmQwNDA2NjJkMmViYjA5NjFkM2Q5ZjMxN2Q4YWNiIn1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJzY29wZSI6IndyaXRlIn0.WJhnUjwaVvckSgOd4QcVvKThN6oc99NiPiwHKYnoG7c`
	defaultSigner, _ := GetSigner(defaultSignerID)
	defaultVerifier, _ := GetVerifier(defaultVerifierID)
	if err := RegisterSigner("_bar", defaultSigner); err != nil {
		t.Fatal(err)
	}
	if err := RegisterVerifier("_bar", defaultVerifier); err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		files   [][2]string
		vc      *VerificationConfig
		wantErr bool
		err     error
	}{
		"no_signature_verification_config": {
			[][2]string{{"/.signatures.json", `{"signatures": []}`}},
			nil,
			true, errors.New("verification key not provided"),
		},
		"no_signatures_file_no_keyid": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{}, "", "", nil),
			true, errors.New("bundle missing .signatures.json file"),
		},
		"no_signatures_file_no_keyid_with_keys": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "", nil),
			true, errors.New("bundle missing .signatures.json file"),
		},
		"no_signatures_file_scope_only": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil),
			true, errors.New("bundle missing .signatures.json file"),
		},
		"no_signatures_file_exclude_only": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "", []string{"data.json"}),
			true, errors.New("bundle missing .signatures.json file"),
		},
		"no_signatures_file_optional_signature": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "", nil).WithOptionalSignature(),
			false, nil,
		},
		"no_signatures_file": {
			[][2]string{{"/.manifest", `{"revision": "quickbrownfaux"}`}},
			NewVerificationConfig(map[string]*KeyConfig{}, "somekey", "", nil),
			true, errors.New("bundle missing .signatures.json file"),
		},
		"no_signatures": {
			[][2]string{{"/.signatures.json", `{"signatures": []}`}},
			NewVerificationConfig(map[string]*KeyConfig{}, "", "", nil),
			true, errors.New(".signatures.json: missing JWT (expected exactly one)"),
		},
		"digest_mismatch": {
			[][2]string{
				{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
				{"/a/b/c/data.json", "[1,2,3]"},
				{"/.manifest", `{"revision": "quickbrownfaux"}`},
			},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil),
			true, errors.New("a/b/c/data.json: digest mismatch (want: 42cfe6768b57bb5f7503c165c28dd07ac5b813554ebc850f2cc35843e7137b1d, got: a615eeaee21de5179de080de8c3052c8da901138406ba71c38c032845f7d54f4)"),
		},
		"signature_with_unknown_keyid": {
			// Only reachable via a directly-supplied, unvalidated config
			[][2]string{
				{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
				{"/.manifest", `{"revision": "quickbrownfaux"}`},
			},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "bar", "write", nil),
			true, errors.New("verification key corresponding to ID bar not found"),
		},
		"no_hashing_alg": {
			[][2]string{
				{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, otherSignedTokenHS256)},
				{"/a/b/c/data.json", "[1,2,3]"},
			},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil),
			true, errors.New("no hashing algorithm provided for file a/b/c/data.json"),
		},
		"exclude_files": {
			[][2]string{
				{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
				{"/.manifest", `{"revision": "quickbrownfaux"}`},
				{"/a/b/c/data.json", "[1,2,3]"},
				{"/http/policy/policy.rego", `package example`},
			},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", []string{".*", "a/b/c/data.json", "http/policy/policy.rego"}),
			false, nil,
		},
		"customer_signer_verifier": {
			[][2]string{
				{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"],"plugin":"_bar"}`, signedTokenHS256)},
				{"/.manifest", `{"revision": "quickbrownfaux"}`},
				{"/a/b/c/data.json", "[1,2,3]"},
				{"/http/policy/policy.rego", `package example`},
			},
			NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", []string{".*", "a/b/c/data.json", "http/policy/policy.rego"}),
			false, nil,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {

			buf := archive.MustWriteTarGz(tc.files)
			reader := NewReader(buf).WithBundleVerificationConfig(tc.vc)
			_, err := reader.Read()

			if tc.wantErr {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}

				if tc.err != nil && tc.err.Error() != err.Error() {
					t.Fatalf("Expected error message %v but got %v", tc.err.Error(), err.Error())
				}
			} else if err != nil {
				t.Fatalf("Unexpected error %v", err)
			}
		})
	}
}

func TestReadWithSignaturesWithBaseDir(t *testing.T) {
	// Signature names are bundle-relative, never prefixed by the base dir.
	signedTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvbyJ9.eyJmaWxlcyI6W3sibmFtZSI6Ii5tYW5pZmVzdCIsImhhc2giOiI1MDdhMmMzOGExNDQxZGI1OGQyY2I4Nzk4MmM0MmFhOTFhNDM0MmVmNDIyYTZiNTQyZWRkZWJlZWY2ZjA0MTJmIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiJhNjE1ZWVhZWUyMWRlNTE3OWRlMDgwZGU4YzMwNTJjOGRhOTAxMTM4NDA2YmE3MWMzOGMwMzI4NDVmN2Q1NGY0IiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6Imh0dHAvcG9saWN5L3BvbGljeS5yZWdvIiwiaGFzaCI6ImY2NjQ0NjFlMzAzYjM3YzIwYzVlMGJlMjkwMDg4MTY3OGNkZjhlODYwYWE0MzNhNWExNGQ0OTRiYTNjNjY2NDkiLCJhbGdvcml0aG0iOiJTSEEtMjU2In1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJzY29wZSI6IndyaXRlIn0.DMgdfdn8HfmkZVGH0C38EWhexXMq7R5nL-VAwbtRy5k`

	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
		{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/http/policy/policy.rego", `package example`},
	}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil)

	buf := archive.MustWriteTarGz(files)

	loader := NewTarballLoaderWithBaseURL(buf, "/foo/bar")
	reader := NewCustomReader(loader).WithBaseDir("/foo/bar").WithBundleVerificationConfig(vc)
	_, err := reader.Read()
	if err != nil {
		t.Fatalf("Unexpected error %v", err)
	}
}

func TestIsSignaturesFile(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/.signatures.json", true},
		{".signatures.json", true},
		{"./.signatures.json", true},
		{"sub/.signatures.json", true},
		{"/a/b/.signatures.json", true},
		{"mybundle/.signatures.json", true},
		{"foosignatures.json", false},
		{"data.signatures.json", false},
		{"/foo/data.signatures.json", false},
		{"signatures.json", false},
		{"/signatures.json", false},
	}
	for _, tc := range cases {
		if got := IsSignaturesFile(tc.path); got != tc.want {
			t.Errorf("IsSignaturesFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestIsStructuredDoc(t *testing.T) {
	// Structured docs are canonicalized before hashing. Everything else is hashed
	// as raw bytes.
	cases := []struct {
		name string
		want bool
	}{
		{"data.json", true},
		{"data.yaml", true},
		{"data.yml", true},
		{".manifest", true},
		{"/a/b/data.yml", true}, // matched by base name, at any depth
		{"/a/b/data.yaml", true},
		{".manifest.pb", false}, // proto manifest is hashed as raw wire bytes
		{"example.rego", false},
		{"policy.wasm", false},
		{"data.signatures.json", false},
		{"foo.yml", false}, // only data.yml, not arbitrary YAML files
		{"foo.yaml", false},
	}
	for _, tc := range cases {
		if got := IsStructuredDoc(tc.name); got != tc.want {
			t.Errorf("IsStructuredDoc(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPreProcessBundleSignaturesFileClassification(t *testing.T) {
	// The signatures file is matched by basename (".signatures.json") but must
	// be at the bundle root. Similarly named files are content, and a second
	// signatures file is rejected when verifying.
	descriptorHasPath := func(descs []*Descriptor, want string) bool {
		for _, d := range descs {
			if d.Path() == want {
				return true
			}
		}
		return false
	}

	t.Run("misnamed files are content, signatures file is metadata", func(t *testing.T) {
		files := [][2]string{
			{"/.signatures.json", `{"plugin":"real"}`},
			{"/foosignatures.json", `{"x":1}`},
			{"/data.signatures.json", `{"x":2}`},
			{"/signatures.json", `{"x":3}`},
			{"/data.json", `{"x":4}`},
		}
		loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")
		b, descs, err := preProcessBundle(loader, false, DefaultSizeLimitBytes, NewCustomReader(loader).checkRootFile)
		if err != nil {
			t.Fatalf("preProcessBundle: %v", err)
		}
		if b.Signatures.Plugin != "real" {
			t.Fatalf("expected /.signatures.json decoded into Signatures, got %+v", b.Signatures)
		}
		for _, want := range []string{"/foosignatures.json", "/data.signatures.json", "/signatures.json", "/data.json"} {
			if !descriptorHasPath(descs, want) {
				t.Errorf("expected %q to be treated as content (present in descriptors)", want)
			}
		}
		if descriptorHasPath(descs, "/.signatures.json") {
			t.Error("/.signatures.json must not be a content descriptor")
		}
	})

	t.Run("signatures file under a wrapping directory is accepted in legacy mode", func(t *testing.T) {
		files := [][2]string{
			{"/mybundle/.signatures.json", `{"plugin":"real"}`},
			{"/mybundle/data.json", `{"x":1}`},
		}
		loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")
		r := NewCustomReader(loader).WithLegacyManifestPlacement(func(string, ...any) {})
		b, descs, err := preProcessBundle(loader, false, DefaultSizeLimitBytes, r.checkRootFile)
		if err != nil {
			t.Fatalf("preProcessBundle: %v", err)
		}
		if b.Signatures.Plugin != "real" {
			t.Fatalf("expected wrapped .signatures.json decoded into Signatures, got %+v", b.Signatures)
		}
		if !descriptorHasPath(descs, "/mybundle/data.json") {
			t.Error("expected /mybundle/data.json to be content")
		}
		if descriptorHasPath(descs, "/mybundle/.signatures.json") {
			t.Error("wrapped .signatures.json must not be a content descriptor")
		}
	})

	t.Run("duplicate root signatures files are rejected when verifying", func(t *testing.T) {
		files := [][2]string{
			{"/.signatures.json", `{"plugin":"real"}`},
			{"/.signatures.json", `{"plugin":"other"}`},
			{"/data.json", `{"x":1}`},
		}
		loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")
		if _, _, err := preProcessBundle(loader, false, DefaultSizeLimitBytes, NewCustomReader(loader).checkRootFile); err == nil || !strings.Contains(err.Error(), "multiple signatures files") {
			t.Fatalf("expected multiple signatures files error, got %v", err)
		}
	})

	t.Run("duplicate and nested signatures files are dropped under skip-verify", func(t *testing.T) {
		files := [][2]string{
			{"/.signatures.json", `{"plugin":"real"}`},
			{"/.signatures.json", `{"plugin":"other"}`},
			{"/sub/.signatures.json", `{"plugin":"nested"}`},
			{"/data.json", `{"x":1}`},
		}
		loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")
		b, descs, err := preProcessBundle(loader, true, DefaultSizeLimitBytes, NewCustomReader(loader).checkRootFile)
		if err != nil {
			t.Fatalf("skipVerify should tolerate multiple signatures files, got %v", err)
		}
		if !b.Signatures.isEmpty() {
			t.Errorf("with skipVerify, Signatures must not be decoded, got %+v", b.Signatures)
		}
		for _, sig := range []string{"/.signatures.json", "/sub/.signatures.json"} {
			if descriptorHasPath(descs, sig) {
				t.Errorf("%q must not be a content descriptor under skipVerify", sig)
			}
		}
		if !descriptorHasPath(descs, "/data.json") {
			t.Error("/data.json must be content")
		}
	})

	t.Run("skip-verify keeps misnamed files as content", func(t *testing.T) {
		files := [][2]string{
			{"/.signatures.json", `{"plugin":"real"}`},
			{"/data.signatures.json", `{"x":1}`},
			{"/data.json", `{"x":2}`},
		}
		loader := NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")
		b, descs, err := preProcessBundle(loader, true, DefaultSizeLimitBytes, NewCustomReader(loader).checkRootFile)
		if err != nil {
			t.Fatalf("preProcessBundle: %v", err)
		}
		if !b.Signatures.isEmpty() {
			t.Errorf("with skipVerify, Signatures must not be decoded, got %+v", b.Signatures)
		}
		if !descriptorHasPath(descs, "/data.signatures.json") {
			t.Error("/data.signatures.json must remain content even with skipVerify")
		}
		if descriptorHasPath(descs, "/.signatures.json") {
			t.Error("/.signatures.json must not be a content descriptor")
		}
	})
}

// signedTestBundle returns a bundle signed with HS256/"secret" under key id "foo".
func signedTestBundle(t *testing.T) Bundle {
	t.Helper()

	module := `package example

p := 1`

	b := Bundle{
		Manifest: Manifest{Revision: "quickbrownfaux"},
		Data:     map[string]any{"a": json.Number("1")},
		Modules: []ModuleFile{
			{
				Path:   "/example.rego",
				URL:    "/example.rego",
				Parsed: ast.MustParseModule(module),
				Raw:    []byte(module),
			},
		},
	}
	b.Manifest.Init()

	if err := b.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", true); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	return b
}

func writeTestBundle(t *testing.T, b Bundle) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer
	if err := NewWriter(&buf).UseModulePath(true).Write(b); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	return &buf
}

// TestReadWithOptionalSignature covers the keys-only config shape: a signature that is present is
// still fully verified, but a bundle without one is accepted.
func TestReadWithOptionalSignature(t *testing.T) {
	keyConfigs := map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}

	tests := map[string]struct {
		update func(*Bundle)
		expErr string
	}{
		"signed_bundle_verified_via_kid": {
			update: func(*Bundle) {},
		},
		"unsigned_bundle_accepted": {
			update: func(b *Bundle) { b.Signatures = SignaturesConfig{} },
		},
		"signed_and_tampered_bundle_rejected": {
			update: func(b *Bundle) { b.Data = map[string]any{"a": json.Number("2")} },
			expErr: "data.json: digest mismatch",
		},
		"unsigned_and_tampered_bundle_accepted": {
			update: func(b *Bundle) {
				b.Signatures = SignaturesConfig{}
				b.Data = map[string]any{"a": json.Number("2")}
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			b := signedTestBundle(t)
			tc.update(&b)

			vc := NewVerificationConfig(keyConfigs, "", "", nil).WithOptionalSignature()
			_, err := NewReader(writeTestBundle(t, b)).WithBundleVerificationConfig(vc).Read()

			if tc.expErr == "" {
				if err != nil {
					t.Fatalf("Unexpected error %v", err)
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

func TestReadStrippedBundleSkipVerify(t *testing.T) {
	b := signedTestBundle(t)
	b.Signatures = SignaturesConfig{}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)

	_, err := NewReader(writeTestBundle(t, b)).
		WithBundleVerificationConfig(vc).
		WithSkipBundleVerification(true).
		Read()
	if err != nil {
		t.Fatalf("Unexpected error %v", err)
	}
}

func TestReadDeltaBundleWithVerificationConfig(t *testing.T) {
	keyConfigs := map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}

	deltaFiles := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux", "roots": ["a"]}`},
		{"/patch.json", `{"data": [{"op": "upsert", "path": "/a/b", "value": "attacker"}]}`},
	}

	// An empty op list is a snapshot, not a delta (Type() keys off len(Patch.Data)),
	// so it must still hit the missing-signature guard rather than the delta branch.
	emptyPatchFiles := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux", "roots": ["a"]}`},
		{"/patch.json", `{"data": []}`},
	}

	tests := map[string]struct {
		files      [][2]string
		vc         *VerificationConfig
		skipVerify bool
		err        string
	}{
		"strict_config_rejects_delta": {
			files: deltaFiles,
			vc:    NewVerificationConfig(keyConfigs, "foo", "", nil),
			err:   "delta bundles do not support signature verification",
		},
		"strict_config_no_keyid_rejects_delta": {
			files: deltaFiles,
			vc:    NewVerificationConfig(keyConfigs, "", "", nil),
			err:   "delta bundles do not support signature verification",
		},
		"strict_config_allowing_unsigned_delta_bundles_accepts_delta": {
			files: deltaFiles,
			vc:    allowUnsignedDeltaBundles(NewVerificationConfig(keyConfigs, "foo", "", nil)),
		},
		"strict_config_not_allowing_unsigned_delta_bundles_rejects_delta": {
			files: deltaFiles,
			vc:    unmarshalVerificationConfig(t, `{"keyid": "foo", "allow_unsigned_delta_bundles": false}`, keyConfigs),
			err:   "delta bundles do not support signature verification",
		},
		"config_allowing_unsigned_delta_bundles_still_requires_snapshot_signature": {
			// The opt-out is delta-only: a stripped snapshot bundle is still rejected
			files: [][2]string{{"/.manifest", `{"revision": "quickbrownfaux", "roots": ["a"]}`}},
			vc:    allowUnsignedDeltaBundles(NewVerificationConfig(keyConfigs, "foo", "", nil)),
			err:   "bundle missing .signatures.json file",
		},
		"optional_signature_config_accepts_delta": {
			files: deltaFiles,
			vc:    NewVerificationConfig(keyConfigs, "", "", nil).WithOptionalSignature(),
		},
		"no_config_accepts_delta": {
			files: deltaFiles,
		},
		"skip_verify_accepts_delta": {
			files:      deltaFiles,
			vc:         NewVerificationConfig(keyConfigs, "foo", "", nil),
			skipVerify: true,
		},
		"empty_patch_is_snapshot": {
			files: emptyPatchFiles,
			vc:    NewVerificationConfig(keyConfigs, "foo", "", nil),
			err:   "bundle missing .signatures.json file",
		},
		"empty_patch_is_snapshot_when_unsigned_delta_bundles_allowed": {
			files: emptyPatchFiles,
			vc:    allowUnsignedDeltaBundles(NewVerificationConfig(keyConfigs, "foo", "", nil)),
			err:   "bundle missing .signatures.json file",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			reader := NewReader(archive.MustWriteTarGz(tc.files)).
				WithBundleVerificationConfig(tc.vc).
				WithSkipBundleVerification(tc.skipVerify)

			_, err := reader.Read()

			if tc.err == "" {
				if err != nil {
					t.Fatalf("Unexpected error %v", err)
				}
				return
			}

			if err == nil {
				t.Fatal("Expected error but got nil")
			}
			if err.Error() != tc.err {
				t.Fatalf("Expected error %q but got %v", tc.err, err)
			}
		})
	}
}

func TestReadWithPatch(t *testing.T) {
	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux",  "roots": ["a"]}`},
		{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
	}

	buf := archive.MustWriteTarGz(files)

	loader := NewTarballLoaderWithBaseURL(buf, "/foo/bar")
	reader := NewCustomReader(loader).WithBaseDir("/foo/bar")
	b, err := reader.Read()
	if err != nil {
		t.Fatalf("Unexpected error %v", err)
	}

	actual := b.Type()
	if actual != DeltaBundleType {
		t.Fatalf("Expected delta bundle but got %v", actual)
	}

	if len(b.Patch.Data) != 2 {
		t.Fatalf("Expected two patch operations but got %v", len(b.Patch.Data))
	}

	p1 := PatchOperation{
		Op:    "add",
		Path:  "/a/b/d",
		Value: "foo",
	}

	p2 := PatchOperation{
		Op:   "remove",
		Path: "a/b/c",
	}

	expected := Patch{Data: []PatchOperation{p1, p2}}

	if !reflect.DeepEqual(b.Patch.Data, expected.Data) {
		t.Fatalf("Expected patch %v but got %v", expected.Data, b.Patch.Data)
	}
}

func TestReadWithPatchExtraFiles(t *testing.T) {
	cases := []struct {
		note  string
		files [][2]string
		err   string
	}{
		{
			note: "extra data file",
			files: [][2]string{
				{"/.manifest", `{"revision": "quickbrownfaux",  "roots": ["a"]}`},
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
				{"/a/b/c/data.json", "[1,2,3]"},
			},
			err: "delta bundle expected to contain only patch file but data files found",
		},
		{
			note: "extra policy file",
			files: [][2]string{
				{"/.manifest", `{"revision": "quickbrownfaux",  "roots": ["a"]}`},
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
				{"/http/policy/policy.rego", `package example`},
			},
			err: "delta bundle expected to contain only patch file but policy files found",
		},
		{
			note: "extra wasm file",
			files: [][2]string{
				{"/.manifest", `{"revision": "quickbrownfaux",  "roots": ["a"]}`},
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
				{"/policy.wasm", `modules-compiled-as-wasm-binary`},
			},
			err: "delta bundle expected to contain only patch file but wasm files found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz(tc.files)
			loader := NewTarballLoaderWithBaseURL(buf, "/foo/bar")
			reader := NewCustomReader(loader).WithBaseDir("/foo/bar")
			_, err := reader.Read()
			if tc.err == "" && err != nil {
				t.Fatal("Unexpected error occurred:", err)
			} else if tc.err != "" && err == nil {
				t.Fatal("Expected error but got success")
			} else if tc.err != "" && err != nil {
				if tc.err != err.Error() {
					t.Fatalf("Expected error to contain %q but got: %v", tc.err, err)
				}
			}
		})
	}

}

func TestReadWithPatchPersistProperty(t *testing.T) {
	cases := []struct {
		note    string
		files   [][2]string
		persist bool
		err     string
	}{
		{
			note: "persist true property",
			files: [][2]string{
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
			},
			persist: true,
			err:     "'persist' property is true in config. persisting delta bundle to disk is not supported",
		},
		{
			note: "persist false property",
			files: [][2]string{
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "a/b/c"}]}`},
			},
			persist: false,
			err:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz(tc.files)
			loader := NewTarballLoaderWithBaseURL(buf, "/foo/bar")
			reader := NewCustomReader(loader).
				WithBundlePersistence(tc.persist).WithBaseDir("/foo/bar")
			_, err := reader.Read()
			if tc.err == "" && err != nil {
				t.Fatal("Unexpected error occurred:", err)
			} else if tc.err != "" && err == nil {
				t.Fatal("Expected error but got success")
			} else if tc.err != "" && err != nil {
				if tc.err != err.Error() {
					t.Fatalf("Expected error to contain %q but got: %v", tc.err, err)
				}
			}
		})
	}
}

func TestReadWithSignaturesExtraFiles(t *testing.T) {
	signedTokenHS256 := `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvbyJ9.eyJmaWxlcyI6W3sibmFtZSI6Ii5tYW5pZmVzdCIsImhhc2giOiI1MDdhMmMzOGExNDQxZGI1OGQyY2I4Nzk4MmM0MmFhOTFhNDM0MmVmNDIyYTZiNTQyZWRkZWJlZWY2ZjA0MTJmIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6ImEvYi9jL2RhdGEuanNvbiIsImhhc2giOiI0MmNmZTY3NjhiNTdiYjVmNzUwM2MxNjVjMjhkZDA3YWM1YjgxMzU1NGViYzg1MGYyY2MzNTg0M2U3MTM3YjFkIiwiYWxnb3JpdGhtIjoiU0hBLTI1NiJ9LHsibmFtZSI6Imh0dHAvcG9saWN5L3BvbGljeS5yZWdvIiwiaGFzaCI6ImE2MTVlZWFlZTIxZGU1MTc5ZGUwODBkZThjMzA1MmM4ZGE5MDExMzg0MDZiYTcxYzM4YzAzMjg0NWY3ZDU0ZjQiLCJhbGdvcml0aG0iOiJTSEEtMjU2In1dLCJpYXQiOjE1OTIyNDgwMjcsImlzcyI6IkpXVFNlcnZpY2UiLCJzY29wZSI6IndyaXRlIn0.Vmm9UDiInUnXXlk-OOjiCy3rR7EVvXS-OFst1rbh3Zo`

	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
		{"/.signatures.json", fmt.Sprintf(`{"signatures": ["%v"]}`, signedTokenHS256)},
	}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "write", nil)

	buf := archive.MustWriteTarGz(files)
	reader := NewReader(buf).WithBundleVerificationConfig(vc)
	_, err := reader.Read()
	if err == nil {
		t.Fatal("Expected error but got nil")
	}

	expected := []string{
		"file(s) [a/b/c/data.json http/policy/policy.rego] specified in bundle signatures but not found in the target bundle",
		"file(s) [http/policy/policy.rego a/b/c/data.json] specified in bundle signatures but not found in the target bundle",
	}

	var found bool
	if err.Error() == expected[0] || err.Error() == expected[1] {
		found = true
	}

	if !found {
		t.Fatalf("Expected error message to be one of %v but got %v", expected, err.Error())
	}
}

func TestVerifyBundleFileHash(t *testing.T) {
	// add files to the bundle and reader
	// compare the hash the for target files
	files := [][2]string{
		{"/.manifest", `{"revision": "quickbrownfaux"}`},
		{"/a/b/c/data.json", "[1,2,3]"},
		{"/a/b/d/data.json", "true"},
		{"/a/b/y/data.yaml", `foo: 1`},
		{"/example/example.rego", `package example`},
		{"/policy.wasm", `modules-compiled-as-wasm-binary`},
		{"/data.json", `{"x": {"y": true}, "a": {"b": {"z": true}}}`},
	}

	buf := archive.MustWriteTarGz(files)
	reader := NewReader(buf)
	reader.files = map[string]FileInfo{}

	expDigests := make([]string, len(files))
	expDigests[0] = "a005c38a509dc2d5a7407b9494efb2ad"
	expDigests[1] = "60f7b5dc86ded48785436192a08dbfd04894d7f1b417c4f8d3714679a7f78cb3c833f16a8559a1cf1f32968747dc1d95ef34826263dacf125ded8f5c374be4c0"
	expDigests[2] = "b326b5062b2f0e69046810717534cb09"
	expDigests[3] = "20f27a640a233e6524fe7d138898583cd43475724806feb26be7f214e1d10b29edf6a0d3cb08f82107a45686b61b8fdabab6406cf4e70efe134f42238dbd70ab"
	expDigests[4] = "ceecc199d432a4eeae305914ea4816cb"
	expDigests[5] = "4f73765168fd8b5c294b739436da312cc5e979faf09f67bf576d36ea79a4f79c70cbb3c33d06ff65f531a9f42abd0a8f4daacc554cb521837e876dc28f56ce89"
	expDigests[6] = "36669864a622563256817033b1fc53db"

	// populate the files on the reader
	// this simulates the files seen by the reader after
	// decoding the signatures in the "signatures.json" file
	for i, f := range files {
		file := FileInfo{
			Name: f[0],
			Hash: expDigests[i],
		}

		if i%2 == 0 {
			file.Algorithm = MD5.String()
		} else {
			file.Algorithm = SHA512.String()
		}

		reader.files[f[0]] = file
	}

	for _, f := range files {
		buf := bytes.NewBufferString(f[1])
		err := reader.verifyBundleFile(f[0], *buf)
		if err != nil {
			t.Fatal(err)
		}
	}

	// check there are no files left on the reader
	if len(reader.files) != 0 {
		t.Fatalf("Expected no files on the reader but got %v", len(reader.files))
	}
}

func TestIsFileExcluded(t *testing.T) {
	cases := []struct {
		note    string
		file    string
		pattern []string
		exp     bool
	}{
		{
			note:    "exact",
			file:    "data.json",
			pattern: []string{"data.json"},
			exp:     true,
		},
		{
			note:    "hidden",
			file:    ".manifest",
			pattern: []string{".*"},
			exp:     true,
		},
		{
			note:    "no_match",
			file:    "data.json",
			pattern: []string{".*"},
			exp:     false,
		},
		{
			note:    "dir_match",
			file:    "/a/b/data.json",
			pattern: []string{"/a/b/*"},
			exp:     true,
		},
		{
			note:    "dir_no_match",
			file:    "/a/b/c/data.json",
			pattern: []string{"/a/b/*"},
			exp:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {

			buf := archive.MustWriteTarGz([][2]string{})
			vc := NewVerificationConfig(map[string]*KeyConfig{}, "", "", tc.pattern)
			reader := NewReader(buf).WithBundleVerificationConfig(vc)
			actual := reader.isFileExcluded(tc.file)

			if actual != tc.exp {
				t.Fatalf("Expected file exclude result for %v %v but got %v", tc.file, tc.exp, actual)
			}
		})
	}
}

func TestReadRootValidation(t *testing.T) {
	cases := []struct {
		note  string
		files [][2]string
		err   string
	}{
		{
			note: "default full extent",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd"}`},
				{"/data.json", `{"a": 1}`},
				{"/x.rego", `package foo`},
			},
			err: "",
		},
		{
			note: "explicit full extent",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": [""]}`},
				{"/data.json", `{"a": 1}`},
				{"/x.rego", `package foo`},
			},
			err: "",
		},
		{
			note: "implicit prefixed",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a/b", "foo"]}`},
				{"/data.json", `{"a": {"b": 1}}`},
				{"/x.rego", `package foo.bar`},
			},
			err: "",
		},
		{
			note: "err empty",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": []}`},
				{"/x.rego", `package foo`},
			},
			err: "manifest roots [] do not permit 'package foo' in module '/x.rego'",
		},
		{
			note: "err overlapped",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a/b", "a"]}`},
			},
			err: "manifest has overlapped roots: 'a/b' and 'a'",
		},
		{
			note: "edge overlapped partial segment",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a", "another_root"]}`},
			},
			err: "",
		},
		{
			note: "err package outside scope",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a", "b", "c/d"]}`},
				{"/a.rego", `package b.c`},
				{"/x.rego", `package c.e`},
			},
			err: "manifest roots [a b c/d] do not permit 'package c.e' in module '/x.rego'",
		},
		{
			note: "err data outside scope",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a", "b", "c/d"]}`},
				{"/data.json", `{"a": 1}`},
				{"/c/e/data.json", `"bad bad bad"`},
			},
			err: "manifest roots [a b c/d] do not permit data at path '/c/e'",
		},
		{
			note: "err data patch outside scope",
			files: [][2]string{
				{"/.manifest", `{"revision": "abcd", "roots": ["a", "b", "c/d"]}`},
				{"/patch.json", `{"data": [{"op": "add", "path": "/a/b/d", "value": "foo"}, {"op": "remove", "path": "/c/e"}]}`},
			},
			err: "manifest roots [a b c/d] do not permit data patch at path 'c/e'",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			buf := archive.MustWriteTarGz(tc.files)
			_, err := NewReader(buf).IncludeManifestInData(true).Read()
			if tc.err == "" && err != nil {
				t.Fatal("Unexpected error occurred:", err)
			} else if tc.err != "" && err == nil {
				t.Fatal("Expected error but got success")
			} else if tc.err != "" && err != nil {
				if !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Expected error to contain %q but got: %v", tc.err, err)
				}
			}
		})
	}
}

func TestRootPathsContain(t *testing.T) {
	tests := []struct {
		note  string
		roots []string
		path  string
		want  bool
	}{
		{
			note:  "empty contains empty",
			roots: []string{""},
			path:  "",
			want:  true,
		},
		{
			note:  "empty contains non-empty",
			roots: []string{""},
			path:  "foo/bar",
			want:  true,
		},
		{
			note:  "single prefix",
			roots: []string{"foo"},
			path:  "foo/bar",
			want:  true,
		},
		{
			note:  "single prefix no match",
			roots: []string{"bar"},
			path:  "foo/bar",
			want:  false,
		},
		{
			note:  "multiple prefix",
			roots: []string{"baz", "foo"},
			path:  "foo/bar",
			want:  true,
		},
		{
			note:  "multiple prefix no match",
			roots: []string{"baz", "qux"},
			path:  "foo/bar",
			want:  false,
		},
		{
			note:  "single exact",
			roots: []string{"foo/bar"},
			path:  "foo/bar",
			want:  true,
		},
		{
			note:  "single exact no match",
			roots: []string{"foo/ba"},
			path:  "foo/bar",
			want:  false,
		},
		{
			note:  "multiple exact",
			roots: []string{"baz/bar", "foo/bar"},
			path:  "foo/bar",
			want:  true,
		},
		{
			note:  "root too long",
			roots: []string{"foo/bar/"},
			path:  "foo/bar",
			want:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			if RootPathsContain(tc.roots, tc.path) != tc.want {
				t.Fatalf("expected %v contains %v to be %v", tc.roots, tc.path, tc.want)
			}
		})
	}
}

func TestReadErrorBadGzip(t *testing.T) {
	buf := bytes.NewBufferString("bad gzip bytes")
	_, err := NewReader(buf).Read()
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestReadErrorBadTar(t *testing.T) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, _ = gw.Write([]byte("bad tar bytes"))
	_ = gw.Close()
	_, err := NewReader(&buf).Read()
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestReadErrorBadContents(t *testing.T) {
	tests := []struct {
		files [][2]string
	}{
		{[][2]string{{"/test.rego", "lkafjasdkljf"}}},
		{[][2]string{{"/data.json", "lskjafkljsdf"}}},
		{[][2]string{{"/data.json", "[1,2,3]"}}},
		{[][2]string{
			{"/a/b/data.json", "[1,2,3]"},
			{"a/b/c/data.json", "true"},
		}},
		{[][2]string{{"/test.rego", ""}}},
		{[][2]string{
			{"/a/b/data.json", `{"c": "foo"}`},
			{"/data.json", `{"a": {"b": {"c": [123]}}}`},
		}},
	}
	for _, test := range tests {
		buf := archive.MustWriteTarGz(test.files)
		_, err := NewReader(buf).Read()
		if err == nil {
			t.Fatal("expected error")
		}
	}

}

func TestRoundtripDeprecatedWrite(t *testing.T) {

	bundle := Bundle{
		Data: map[string]any{
			"foo": map[string]any{
				"bar": []any{json.Number("1"), json.Number("2"), json.Number("3")},
				"baz": true,
				"qux": "hello",
			},
		},
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte(`package foo.corge`),
			},
		},
		WasmModules: []WasmModuleFile{
			{
				Path: "/policy.wasm",
				URL:  "/policy.wasm",
				Raw:  []byte("modules-compiled-as-wasm-binary"),
			},
		},
		Manifest: Manifest{
			Revision: "quickbrownfaux",
		},
	}

	var buf bytes.Buffer

	if err := Write(&buf, bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	bundle2, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if !bundle2.Equal(bundle) {
		t.Fatalf("\nExp: %+v\nGot: %+v", bundle, bundle2)
	}

}

func TestRoundtrip(t *testing.T) {

	bundle := Bundle{
		Data: map[string]any{
			"foo": map[string]any{
				"bar": []any{json.Number("1"), json.Number("2"), json.Number("3")},
				"baz": true,
				"qux": "hello",
			},
		},
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte("package foo.corge\n"),
			},
		},
		WasmModules: []WasmModuleFile{
			{
				Path: "/policy.wasm",
				URL:  "/policy.wasm",
				Raw:  []byte("modules-compiled-as-wasm-binary"),
			},
		},
		CompiledRules: []byte("compiled-rule-sets"),
		Manifest: Manifest{
			Roots:    &[]string{""},
			Revision: "quickbrownfaux",
			Metadata: map[string]any{"version": "v1", "hello": "world"},
		},
	}

	if err := bundle.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	var buf bytes.Buffer

	if err := NewWriter(&buf).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)

	bundle2, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read()
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if !bundle2.Equal(bundle) {
		t.Fatal("Exp:", bundle, "\n\nGot:", bundle2)
	}

	if !reflect.DeepEqual(bundle2.Signatures, bundle.Signatures) {
		t.Fatal("Expected signatures to be same")
	}
}

func TestRoundtrip_RegoV2Import(t *testing.T) {
	v0, v1, v2 := 0, 1, 2
	tests := []struct {
		note        string
		regoVersion ast.RegoVersion
		manifest    Manifest
	}{
		{
			note:        "v1",
			regoVersion: ast.RegoV1,
			manifest:    Manifest{Roots: &[]string{""}, Revision: "r"},
		},
		{
			note:        "v0 manifest",
			regoVersion: ast.RegoV0,
			manifest:    Manifest{Roots: &[]string{""}, Revision: "r", RegoVersion: &v0},
		},
		{
			note:        "v2 manifest",
			regoVersion: ast.RegoV2,
			manifest:    Manifest{Roots: &[]string{""}, Revision: "r", RegoVersion: &v2},
		},
		{
			note:        "v1 manifest, v2 per-file override",
			regoVersion: ast.RegoV2,
			manifest: Manifest{Roots: &[]string{""}, Revision: "r", RegoVersion: &v1,
				FileRegoVersions: map[string]int{"/foo/policy.rego": 2}},
		},
	}

	module := `package foo
		import rego.v2
		
		allow if input.a or not { input.b; input.c }`

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			bundle := Bundle{
				Data: map[string]any{},
				Modules: []ModuleFile{
					{
						URL:    "/foo/policy.rego",
						Path:   "/foo/policy.rego",
						Parsed: ast.MustParseModuleWithOpts(module, ast.ParserOptions{RegoVersion: tc.regoVersion}),
						Raw:    []byte(module),
					},
				},
				Manifest: tc.manifest,
			}

			if err := bundle.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
				t.Fatal("Unexpected error:", err)
			}

			var buf bytes.Buffer
			if err := NewWriter(&buf).Write(bundle); err != nil {
				t.Fatal("Unexpected error:", err)
			}

			vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)

			bundle2, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read()
			if err != nil {
				t.Fatal("Unexpected error:", err)
			}

			if !bundle2.Equal(bundle) {
				t.Fatal("Exp:", bundle, "\n\nGot:", bundle2)
			}
			if !bundle2.Manifest.Equal(tc.manifest) {
				t.Fatal("Exp manifest:", tc.manifest, "\n\nGot:", bundle2.Manifest)
			}
		})
	}
}

func TestWriterRejectsMixedPlanManifestFormats(t *testing.T) {
	manifest := Manifest{Roots: &[]string{""}, Revision: "r"}

	t.Run("proto manifest with JSON plan", func(t *testing.T) {
		b := Bundle{
			Manifest: manifest,
			PlanModules: []PlanModuleFile{{
				Path: PlanFile, URL: PlanFile, Raw: []byte("{}"),
			}},
		}
		b.SetManifestProto(true)
		err := NewWriter(io.Discard).Write(b)
		if err == nil || !strings.Contains(err.Error(), "proto manifest but JSON plan") {
			t.Fatalf("expected mixed-format error, got: %v", err)
		}
	})

	t.Run("JSON manifest with proto plan", func(t *testing.T) {
		b := Bundle{
			Manifest: manifest,
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x00},
			}},
		}
		err := NewWriter(io.Discard).Write(b)
		if err == nil || !strings.Contains(err.Error(), "JSON manifest but proto plan") {
			t.Fatalf("expected mixed-format error, got: %v", err)
		}
	})

	t.Run("empty manifest exempts proto plan", func(t *testing.T) {
		b := Bundle{
			Manifest: Manifest{},
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x00},
			}},
		}
		if err := NewWriter(io.Discard).Write(b); err != nil {
			t.Fatalf("expected empty-manifest write to succeed, got: %v", err)
		}
	})

	t.Run("uniform proto succeeds", func(t *testing.T) {
		b := Bundle{
			Manifest: manifest,
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x00},
			}},
		}
		b.SetManifestProto(true)
		if err := NewWriter(io.Discard).Write(b); err != nil {
			t.Fatalf("expected uniform-proto write to succeed, got: %v", err)
		}
	})
}

func TestCompiledRulesFile(t *testing.T) {
	files := [][2]string{
		{"/.manifest", `{"generated": true}`},
		{"/a.rego", "package a\np := 1\n"},
		{"/compiled_rules.bin", "compiled-rule-sets"},
		{"/a/compiled_rules.bin", "not at the root"},
	}
	b, err := NewReader(archive.MustWriteTarGz(files)).Read()
	if err != nil {
		t.Fatal(err)
	}
	if string(b.CompiledRules) != "compiled-rule-sets" {
		t.Fatalf("expected the compiled rules at the root, got %q", b.CompiledRules)
	}

	b.CompiledRules = []byte("tampered")
	if err := b.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
		t.Fatal(err)
	}
	b.CompiledRules = []byte("tampered again")
	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(b); err != nil {
		t.Fatal(err)
	}
	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)
	if _, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read(); err == nil || !strings.Contains(err.Error(), compiledRulesFile) {
		t.Fatalf("expected verification of %v to fail, got %v", compiledRulesFile, err)
	}
}

func TestRoundtripWithProtoManifestSigned(t *testing.T) {

	bundle := Bundle{
		Data: map[string]any{
			"foo": map[string]any{
				"bar": []any{json.Number("1"), json.Number("2"), json.Number("3")},
			},
		},
		PlanModules: []PlanModuleFile{
			{
				Path: PlanProtoFile,
				URL:  PlanProtoFile,
				Raw:  []byte("plan-proto-bytes"),
			},
		},
		Manifest: Manifest{
			Roots:    &[]string{""},
			Revision: "quickbrownfaux",
			Metadata: map[string]any{"version": "v1", "hello": "world"},
		},
	}
	bundle.SetManifestProto(true)

	if err := bundle.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)
	bundle2, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read()
	if err != nil {
		t.Fatalf("verify failed for proto-manifest bundle: %v", err)
	}

	if bundle2.Manifest.Revision != bundle.Manifest.Revision {
		t.Fatalf("manifest not preserved through proto round-trip: got revision %q", bundle2.Manifest.Revision)
	}
	if !reflect.DeepEqual(bundle2.Signatures, bundle.Signatures) {
		t.Fatal("expected signatures to be same after read")
	}
}

func TestReadProtoManifestPreservesFormatIntent(t *testing.T) {
	src := Bundle{
		Data: map[string]any{},
		Manifest: Manifest{
			Roots:    &[]string{""},
			Revision: "abc",
		},
	}
	src.SetManifestProto(true)

	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(src); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.manifestProto {
		t.Fatal("Reader did not propagate manifestProto onto the loaded bundle")
	}

	var out bytes.Buffer
	if err := NewWriter(&out).Write(loaded); err != nil {
		t.Fatal(err)
	}
	gr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gr)
	var sawProto, sawJSON bool
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch h.Name {
		case "/.manifest.pb":
			sawProto = true
		case "/.manifest":
			sawJSON = true
		}
	}
	if !sawProto {
		t.Error("re-written bundle missing /.manifest.pb")
	}
	if sawJSON {
		t.Error("re-written bundle silently downgraded to /.manifest")
	}
}

func TestRoundtripSigned_RegoVersionIsVerified(t *testing.T) {
	for _, proto := range []bool{false, true} {
		t.Run(fmt.Sprintf("proto manifest: %v", proto), func(t *testing.T) {
			module := `package foo

allow if input.a or not { input.b; input.c }`

			v2 := 2
			bundle := Bundle{
				Data: map[string]any{},
				Modules: []ModuleFile{
					{
						URL:    "/foo/policy.rego",
						Path:   "/foo/policy.rego",
						Parsed: ast.MustParseModuleWithOpts(module, ast.ParserOptions{RegoVersion: ast.RegoV2}),
						Raw:    []byte(module),
					},
				},
				Manifest: Manifest{Roots: &[]string{""}, Revision: "r", RegoVersion: &v2},
			}
			bundle.SetManifestProto(proto)

			if err := bundle.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
				t.Fatal("Unexpected error:", err)
			}
			vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "foo", "", nil)

			var buf bytes.Buffer
			if err := NewWriter(&buf).Write(bundle); err != nil {
				t.Fatal("Unexpected error:", err)
			}
			read, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read()
			if err != nil {
				t.Fatal("Unexpected error:", err)
			}
			if v := read.RegoVersion(ast.RegoV1); v != ast.RegoV2 {
				t.Fatalf("expected rego version %v, got %v", ast.RegoV2, v)
			}

			// The rego-version is part of the signed manifest: changing it after signing fails verification.
			v1 := 1
			bundle.Manifest.RegoVersion = &v1
			buf.Reset()
			if err := NewWriter(&buf).Write(bundle); err != nil {
				t.Fatal("Unexpected error:", err)
			}
			_, err = NewReader(&buf).WithBundleVerificationConfig(vc).Read()
			if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
				t.Fatalf("expected digest mismatch for a rego-version changed after signing, got %v", err)
			}
		})
	}
}

func TestRoundtripWithPlanModules(t *testing.T) {

	b := Bundle{
		Data: map[string]any{},
		PlanModules: []PlanModuleFile{
			{
				URL:  "/plan.json",
				Path: "/plan.json",
				Raw:  []byte(`{"foo": 7}`), // NOTE(tsandall): contents are ignored
			},
		},
	}

	var buf bytes.Buffer
	if err := Write(&buf, b); err != nil {
		t.Fatal(err)
	}

	b2, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal(err)
	}

	if len(b2.PlanModules) != 1 ||
		b2.PlanModules[0].Path != b.PlanModules[0].Path ||
		b2.PlanModules[0].URL != b.PlanModules[0].URL ||
		!bytes.Equal(b2.PlanModules[0].Raw, b.PlanModules[0].Raw) {
		t.Fatalf("expected %+v but got %+v", b, b2)
	}
}

func TestRoundtripDeltaBundle(t *testing.T) {

	// replace a value
	p1 := PatchOperation{
		Op:    "replace",
		Path:  "a/baz",
		Value: "bux",
	}

	// add a new object member
	p2 := PatchOperation{
		Op:    "add",
		Path:  "/a/foo",
		Value: []string{"hello", "world"},
	}

	bundle := Bundle{
		Patch: Patch{Data: []PatchOperation{p1, p2}},
		Manifest: Manifest{
			Revision: "delta",
			Roots:    &[]string{"a"},
		},
	}

	var buf bytes.Buffer

	if err := NewWriter(&buf).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	bundle2, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if !bundle2.Equal(bundle) {
		t.Fatal("Exp:", bundle, "\n\nGot:", bundle2)
	}
}

func TestWriterUsePath(t *testing.T) {

	bundle := Bundle{
		Data: map[string]any{},
		Modules: []ModuleFile{
			{
				URL:    "/url.rego",
				Path:   "/path.rego",
				Parsed: ast.MustParseModule(`package x`),
				Raw:    []byte("package x\n"),
			},
		},
		Manifest: Manifest{Revision: "quickbrownfaux"},
	}

	var buf bytes.Buffer

	if err := NewWriter(&buf).UseModulePath(true).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	bundle2, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if bundle2.Modules[0].URL != "/path.rego" || bundle2.Modules[0].Path != "/path.rego" {
		t.Fatal("expected module path to be used but got:", bundle2.Modules[0])
	}
}

func TestWriterSkipEmptyManifest(t *testing.T) {

	bundle := Bundle{
		Data:     map[string]any{},
		Manifest: Manifest{},
	}

	var buf bytes.Buffer

	if err := NewWriter(&buf).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	gr, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}

	tr := tar.NewReader(gr)
	for {
		f, err := tr.Next()
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}

		if f.Name != "/data.json" {
			t.Fatal("expected only /data.json and /.manifest but got:", f.Name)
		}
	}
}

func TestGenerateSignature(t *testing.T) {
	signatures := SignaturesConfig{Signatures: []string{"some_token"}}

	bundle := Bundle{
		Data: map[string]any{
			"foo": map[string]any{
				"bar": []any{json.Number("1"), json.Number("2"), json.Number("3")},
				"baz": true,
				"qux": "hello",
			},
		},
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte("package foo.corge\n"),
			},
		},
		Wasm: []byte("modules-compiled-as-wasm-binary"),
		Manifest: Manifest{
			Revision: "quickbrownfaux",
		},
		Signatures: signatures,
	}

	sc := NewSigningConfig("secret", "HS256", "")

	err := bundle.GenerateSignature(sc, "", false)
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if reflect.DeepEqual(signatures, bundle.Signatures) {
		t.Fatal("Expected signatures to be different")
	}

	current := bundle.Signatures
	err = bundle.GenerateSignature(sc, "", false)
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if !reflect.DeepEqual(current, bundle.Signatures) {
		t.Fatal("Expected signatures to be same")
	}
}

func TestGenerateSignatureWithPlugin(t *testing.T) {
	signatures := SignaturesConfig{Signatures: []string{"some_token"}, Plugin: "_foo"}

	bundle := Bundle{
		Data: map[string]any{
			"foo": map[string]any{
				"bar": []any{json.Number("1"), json.Number("2"), json.Number("3")},
				"baz": true,
				"qux": "hello",
			},
		},
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte("package foo.corge\n"),
			},
		},
		Wasm: []byte("modules-compiled-as-wasm-binary"),
		Manifest: Manifest{
			Revision: "quickbrownfaux",
		},
		Signatures: signatures,
	}

	defaultSigner, _ := GetSigner(defaultSignerID)
	defaultVerifier, _ := GetVerifier(defaultVerifierID)
	if err := RegisterSigner("_foo", defaultSigner); err != nil {
		t.Fatal(err)
	}
	if err := RegisterVerifier("_foo", defaultVerifier); err != nil {
		t.Fatal(err)
	}
	sc := NewSigningConfig("secret", "HS256", "").WithPlugin("_foo")

	err := bundle.GenerateSignature(sc, "", false)
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if reflect.DeepEqual(signatures, bundle.Signatures) {
		t.Fatal("Expected signatures to be different")
	}

	current := bundle.Signatures
	err = bundle.GenerateSignature(sc, "", false)
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if !reflect.DeepEqual(current, bundle.Signatures) {
		t.Fatal("Expected signatures to be same")
	}
}

func TestFormatModulesRaw(t *testing.T) {

	bundle1 := Bundle{
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte("package foo.corge\n"),
			},
		},
	}

	bundle2 := Bundle{
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    []byte("package foo.corge"),
			},
		},
	}

	tests := map[string]struct {
		bundle Bundle
		exp    bool
	}{
		"equal":     {bundle: bundle1, exp: true},
		"not_equal": {bundle: bundle2, exp: false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {

			orig := tc.bundle.Modules[0].Raw
			err := tc.bundle.FormatModules(false)
			if err != nil {
				t.Fatal("Unexpected error:", err)
			}

			actual := bytes.Equal(orig, tc.bundle.Modules[0].Raw)
			if actual != tc.exp {
				t.Fatalf("Expected result %v but got %v", tc.exp, actual)
			}
		})
	}
}

func TestFormatModulesParsed(t *testing.T) {

	bundle := Bundle{
		Modules: []ModuleFile{
			{
				URL:    "/foo/corge/corge.rego",
				Path:   "/foo/corge/corge.rego",
				Parsed: ast.MustParseModule(`package foo.corge`),
				Raw:    nil,
			},
		},
	}

	tests := map[string]struct {
		bundle Bundle
	}{
		"parsed": {bundle: bundle},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {

			err := tc.bundle.FormatModules(false)
			if err != nil {
				t.Fatal("Unexpected error:", err)
			}

			exp := []byte("package foo.corge\n")
			if !bytes.Equal(tc.bundle.Modules[0].Raw, exp) {
				t.Fatalf("Expected raw policy %v but got %v", exp, tc.bundle.Modules[0].Raw)
			}
		})
	}
}

func TestHashBundleFiles(t *testing.T) {
	h, _ := NewSignatureHasher(SHA256)

	tests := map[string]struct {
		data     map[string]any
		manifest Manifest
		wasm     []byte
		plan     []byte
		exp      int
	}{
		"no_content":                 {map[string]any{}, Manifest{}, nil, nil, 1},
		"data":                       {map[string]any{"foo": "bar"}, Manifest{}, nil, nil, 1},
		"data_and_manifest":          {map[string]any{"foo": "bar"}, Manifest{Revision: "quickbrownfaux"}, []byte{}, nil, 2},
		"data_and_manifest_and_wasm": {map[string]any{"foo": "bar"}, Manifest{Revision: "quickbrownfaux"}, []byte("modules-compiled-as-wasm-binary"), nil, 3},
		"data_and_plan":              {map[string]any{"foo": "bar"}, Manifest{Revision: "quickbrownfaux"}, nil, []byte("not a plan but good enough"), 3},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {

			var plans []PlanModuleFile
			if len(tc.plan) > 0 {
				plans = append(plans, PlanModuleFile{
					URL:  "/plan.json",
					Path: "/plan.json",
					Raw:  tc.plan,
				})
			}

			f, err := hashBundleFiles(h, &Bundle{Data: tc.data, Manifest: tc.manifest, Wasm: tc.wasm, PlanModules: plans}, false)
			if err != nil {
				t.Fatal("Unexpected error:", err)
			}

			if len(f) != tc.exp {
				t.Fatalf("Expected %v file(s) to be added to the signature but got %v", tc.exp, len(f))
			}
		})
	}
}

func TestWriterUseURL(t *testing.T) {

	bundle := Bundle{
		Data: map[string]any{},
		Modules: []ModuleFile{
			{
				URL:    "/url.rego",
				Path:   "/path.rego",
				Parsed: ast.MustParseModule(`package x`),
				Raw:    []byte("package x\n"),
			},
		},
		Manifest: Manifest{Revision: "quickbrownfaux"},
	}

	var buf bytes.Buffer

	if err := NewWriter(&buf).UseModulePath(false).Write(bundle); err != nil {
		t.Fatal("Unexpected error:", err)
	}

	bundle2, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal("Unexpected error:", err)
	}

	if bundle2.Modules[0].URL != "/url.rego" || bundle2.Modules[0].Path != "/url.rego" {
		t.Fatal("expected module path to be used but got:", bundle2.Modules[0])
	}
}

func TestRootPathsOverlap(t *testing.T) {
	cases := []struct {
		note     string
		rootA    string
		rootB    string
		expected bool
	}{
		{"both empty", "", "", true},
		{"a empty", "", "foo/bar", true},
		{"b empty", "foo/bar", "", true},
		{"no overlap", "a/b/c", "x/y", false},
		{"partial segment overlap a", "a/b", "a/banana", false},
		{"partial segment overlap b", "a/banana", "a/b", false},
		{"overlap a", "a/b", "a/b/c", true},
		{"overlap b", "a/b/c", "a/b", true},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			actual := RootPathsOverlap(tc.rootA, tc.rootB)
			if actual != tc.expected {
				t.Errorf("Expected %t, got %t", tc.expected, actual)
			}
		})
	}
}

func TestParsedModules(t *testing.T) {
	cases := []struct {
		note            string
		bundle          Bundle
		name            string
		expectedModules []string
	}{
		{
			note: "base",
			bundle: Bundle{
				Modules: []ModuleFile{
					{
						Path:   "/foo/policy.rego",
						Parsed: ast.MustParseModule(`package foo`),
						Raw:    []byte(`package foo`),
					},
				},
			},
			name: "test-bundle",
			expectedModules: []string{
				"test-bundle/foo/policy.rego",
			},
		},
		{
			note: "filepath name",
			bundle: Bundle{
				Modules: []ModuleFile{
					{
						Path:   "/foo/policy.rego",
						Parsed: ast.MustParseModule(`package foo`),
						Raw:    []byte(`package foo`),
					},
				},
			},
			name: "/some/system/path",
			expectedModules: []string{
				"/some/system/path/foo/policy.rego",
			},
		},
		{
			note: "file url name",
			bundle: Bundle{
				Modules: []ModuleFile{
					{
						Path:   "/foo/policy.rego",
						Parsed: ast.MustParseModule(`package foo`),
						Raw:    []byte(`package foo`),
					},
				},
			},
			name: "file:///some/system/path",
			expectedModules: []string{
				"/some/system/path/foo/policy.rego",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsedMods := tc.bundle.ParsedModules(tc.name)

			for _, exp := range tc.expectedModules {
				mod, ok := parsedMods[exp]
				if !ok {
					t.Fatalf("Missing expected module %s, got: %+v", exp, parsedMods)
				}
				if mod == nil {
					t.Fatal("Expected module to be non-nil")
				}
			}
		})
	}
}

func TestMergeCorruptManifest(t *testing.T) {
	_, err := Merge([]*Bundle{
		{},
		{},
	})
	if err == nil || err.Error() != "bundle manifest not initialized" {
		t.Fatal("unexpected error:", err)
	}
}

func TestMergeRejectsMixedFormats(t *testing.T) {
	rootEmpty := &[]string{""}

	t.Run("mixed plan formats", func(t *testing.T) {
		jsonBundle := &Bundle{
			Manifest: Manifest{Roots: rootEmpty},
			PlanModules: []PlanModuleFile{{
				Path: PlanFile, URL: PlanFile, Raw: []byte("{}"),
			}},
		}
		protoBundle := &Bundle{
			Manifest: Manifest{Roots: rootEmpty},
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x00},
			}},
		}
		_, err := Merge([]*Bundle{jsonBundle, protoBundle})
		if err == nil {
			t.Fatal("expected error for mixed plan formats, got nil")
		}
		if !strings.Contains(err.Error(), "mixed plan formats") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("mixed manifest formats", func(t *testing.T) {
		jsonManifestBundle := &Bundle{
			Manifest: Manifest{Roots: rootEmpty, Revision: "j"},
		}
		protoManifestBundle := &Bundle{
			Manifest: Manifest{Roots: rootEmpty, Revision: "p"},
		}
		protoManifestBundle.SetManifestProto(true)

		_, err := Merge([]*Bundle{jsonManifestBundle, protoManifestBundle})
		if err == nil {
			t.Fatal("expected error for mixed manifest formats, got nil")
		}
		if !strings.Contains(err.Error(), "mixed manifest formats") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("uniform proto inputs propagate flag", func(t *testing.T) {
		a := &Bundle{
			Manifest: Manifest{Roots: &[]string{"a"}, Revision: "a"},
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x00},
			}},
		}
		a.SetManifestProto(true)
		b := &Bundle{
			Manifest: Manifest{Roots: &[]string{"b"}, Revision: "b"},
			PlanModules: []PlanModuleFile{{
				Path: PlanProtoFile, URL: PlanProtoFile, Raw: []byte{0x01},
			}},
		}
		b.SetManifestProto(true)

		merged, err := Merge([]*Bundle{a, b})
		if err != nil {
			t.Fatalf("expected uniform-format merge to succeed, got %v", err)
		}
		if !merged.manifestProto {
			t.Fatal("merged bundle should carry manifestProto=true forward from inputs")
		}
	})
}

func TestMerge(t *testing.T) {

	expRegoVersion := ast.DefaultRegoVersion.Int()

	cases := []struct {
		note       string
		bundles    []*Bundle
		wantBundle *Bundle
		wantErr    error
	}{
		{
			note:    "empty list",
			wantErr: errors.New("expected at least one bundle"),
		},
		{
			note: "generated if all are",
			bundles: []*Bundle{
				{Manifest: Manifest{Roots: &[]string{"a"}, Generated: true}, Data: map[string]any{}},
				{Manifest: Manifest{Roots: &[]string{"b"}, Generated: true}, Data: map[string]any{}},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{Roots: &[]string{"a", "b"}, RegoVersion: &expRegoVersion, Generated: true},
				Data:     map[string]any{},
			},
		},
		{
			note: "compiled if all are",
			bundles: []*Bundle{
				{Manifest: Manifest{Roots: &[]string{"a"}, Compiled: true}, Data: map[string]any{}},
				{Manifest: Manifest{Roots: &[]string{"b"}, Compiled: true}, Data: map[string]any{}},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{Roots: &[]string{"a", "b"}, RegoVersion: &expRegoVersion, Compiled: true},
				Data:     map[string]any{},
			},
		},
		{
			note: "not compiled if one isn't",
			bundles: []*Bundle{
				{Manifest: Manifest{Roots: &[]string{"a"}, Compiled: true}, Data: map[string]any{}},
				{Manifest: Manifest{Roots: &[]string{"b"}}, Data: map[string]any{}},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{Roots: &[]string{"a", "b"}, RegoVersion: &expRegoVersion},
				Data:     map[string]any{},
			},
		},
		{
			note: "not generated if one isn't",
			bundles: []*Bundle{
				{Manifest: Manifest{Roots: &[]string{"a"}, Generated: true}, Data: map[string]any{}},
				{Manifest: Manifest{Roots: &[]string{"b"}}, Data: map[string]any{}},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{Roots: &[]string{"a", "b"}, RegoVersion: &expRegoVersion},
				Data:     map[string]any{},
			},
		},
		{
			note: "no op",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Revision: "abcdef",
					},
					Modules: []ModuleFile{
						{
							Path:   "x.rego",
							Parsed: ast.MustParseModule(`package foo`),
							Raw:    []byte("package foo"),
						},
					},
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Revision:         "abcdef",
					Roots:            &[]string{""},
					RegoVersion:      &expRegoVersion,
					FileRegoVersions: map[string]int{},
				},
				Modules: []ModuleFile{
					{
						Path:   "x.rego",
						Parsed: ast.MustParseModule(`package foo`),
						Raw:    []byte("package foo"),
					},
				},
			},
		},
		{
			note: "wasm merge legacy error",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo",
						},
					},
					Wasm: []byte("not really wasm, but good enough"),
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"bar",
						},
					},
					Wasm: []byte("not really wasm, but good enough"),
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Roots: &[]string{
						"foo",
						"bar",
					},
					RegoVersion: &expRegoVersion,
				},
				Data: map[string]any{},
			},
		},
		{
			note: "wasm merge ok",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"logs",
						},
					},
					WasmModules: []WasmModuleFile{
						{
							URL:         "logs/mask/policy.wasm",
							Path:        "logs/mask/policy.wasm",
							Entrypoints: []ast.Ref{ast.MustParseRef("system.log.mask")},
							Raw:         []byte("not really wasm, but good enough"),
						},
					},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"authz",
						},
					},
					WasmModules: []WasmModuleFile{
						{
							URL:         "authz/allow/policy.wasm",
							Path:        "authz/allow/policy.wasm",
							Entrypoints: []ast.Ref{ast.MustParseRef("authz.allow")},
							Raw:         []byte("not really wasm, but good enough"),
						},
					},
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Roots: &[]string{
						"logs",
						"authz",
					},
					RegoVersion: &expRegoVersion,
				},
				WasmModules: []WasmModuleFile{
					{
						URL:         "logs/mask/policy.wasm",
						Path:        "logs/mask/policy.wasm",
						Entrypoints: []ast.Ref{ast.MustParseRef("system.log.mask")},
						Raw:         []byte("not really wasm, but good enough"),
					},
					{
						URL:         "authz/allow/policy.wasm",
						Path:        "authz/allow/policy.wasm",
						Entrypoints: []ast.Ref{ast.MustParseRef("authz.allow")},
						Raw:         []byte("not really wasm, but good enough"),
					},
				},
				Data: map[string]any{},
			},
		},
		{
			note: "merge policy",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo",
						},
					},
					Modules: []ModuleFile{
						{
							URL:    "foo/bar.rego",
							Parsed: ast.MustParseModule(`package foo`),
							Raw:    []byte("package foo"),
						},
					},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"baz",
						},
					},
					Modules: []ModuleFile{
						{
							URL:    "baz/qux.rego",
							Parsed: ast.MustParseModule(`package baz`),
							Raw:    []byte("package baz"),
						},
					},
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Roots: &[]string{
						"foo",
						"baz",
					},
					RegoVersion: &expRegoVersion,
				},
				Modules: []ModuleFile{
					{
						URL:    "foo/bar.rego",
						Parsed: ast.MustParseModule(`package foo`),
						Raw:    []byte("package foo"),
					},
					{
						URL:    "baz/qux.rego",
						Parsed: ast.MustParseModule(`package baz`),
						Raw:    []byte("package baz"),
					},
				},
				Data: map[string]any{},
			},
		},
		{
			note: "merge data",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo/bar",
						},
					},
					Data: map[string]any{
						"foo": map[string]any{
							"bar": "val1",
						},
					},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"baz",
						},
					},
					Data: map[string]any{
						"baz": "val2",
					},
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Roots: &[]string{
						"foo/bar",
						"baz",
					},
					RegoVersion: &expRegoVersion,
				},
				Data: map[string]any{
					"foo": map[string]any{
						"bar": "val1",
					},
					"baz": "val2",
				},
			},
		},
		{
			note: "merge empty data",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo/bar",
						},
					},
					Data: map[string]any{},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"baz",
						},
					},
					Data: map[string]any{},
				},
			},
			wantBundle: &Bundle{
				Manifest: Manifest{
					Roots: &[]string{
						"foo/bar",
						"baz",
					},
					RegoVersion: &expRegoVersion,
				},
				Data: map[string]any{},
			},
		},
		{
			note: "merge plans",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{"a"},
					},
					PlanModules: []PlanModuleFile{
						{
							URL:  "a/plan.json",
							Path: "a/plan.json",
							Raw:  []byte("not a real plan but good enough"),
						},
					},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{"b"},
					},
					PlanModules: []PlanModuleFile{
						{
							URL:  "b/plan.json",
							Path: "b/plan.json",
							Raw:  []byte("not a real plan but good enough"),
						},
					},
				},
			},
			wantBundle: &Bundle{
				Data: map[string]any{},
				Manifest: Manifest{
					Roots:       &[]string{"a", "b"},
					RegoVersion: &expRegoVersion,
				},
				PlanModules: []PlanModuleFile{
					{
						URL:  "a/plan.json",
						Path: "a/plan.json",
						Raw:  []byte("not a real plan but good enough"),
					},
					{
						URL:  "b/plan.json",
						Path: "b/plan.json",
						Raw:  []byte("not a real plan but good enough"),
					},
				},
			},
		},
		{
			note: "conflicting roots",
			bundles: []*Bundle{
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo/bar",
						},
					},
				},
				{
					Manifest: Manifest{
						Roots: &[]string{
							"foo",
						},
					},
				},
			},
			wantErr: errors.New("manifest has overlapped roots: 'foo/bar' and 'foo'"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			for i := range tc.bundles {
				if err := tc.bundles[i].Manifest.validateAndInjectDefaults(tc.bundles[i]); err != nil {
					panic(err)
				}
			}
			b, err := Merge(tc.bundles)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatal("expected error")
				} else if err.Error() != tc.wantErr.Error() {
					t.Fatalf("expected error %q but got: %q", tc.wantErr, err)
				}
			} else if err != nil {
				t.Fatal("unexpected error:", err)
			} else if !b.Equal(*tc.wantBundle) {
				t.Fatalf("Expected:\n\n%v\n\nGot:\n\n%v", tc.wantBundle, b)
			} else if !reflect.DeepEqual(b.Manifest, tc.wantBundle.Manifest) {
				t.Fatalf("Expected manifest:\n\n%v\n\nGot manifest:\n\n%v", tc.wantBundle.Manifest, b.Manifest)
			}
		})
	}
}

func TestReaderManifestPlacement(t *testing.T) {
	const rootErr = "must be at the bundle root"

	type result struct {
		b     Bundle
		warns []string
		err   error
	}
	read := func(files [][2]string, legacy, skipVerify bool) result {
		var res result
		r := NewCustomReader(NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")).
			WithSkipBundleVerification(skipVerify)
		if legacy {
			r = r.WithLegacyManifestPlacement(func(f string, a ...any) {
				res.warns = append(res.warns, fmt.Sprintf(f, a...))
			})
		}
		res.b, res.err = r.Read()
		return res
	}

	nested := [][2]string{
		{"/bundle/.manifest", `{"revision": "rev1"}`},
		{"/bundle/data.json", `{"x": 1}`},
	}

	t.Run("strict rejects nested manifest", func(t *testing.T) {
		res := read(nested, false, false)
		if res.err == nil || !strings.Contains(res.err.Error(), rootErr) {
			t.Fatalf("expected %q error, got %v", rootErr, res.err)
		}
	})

	t.Run("legacy loads nested manifest with one warning", func(t *testing.T) {
		res := read(nested, true, false)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.b.Manifest.Revision != "rev1" {
			t.Errorf("expected revision rev1, got %q", res.b.Manifest.Revision)
		}
		exp := map[string]any{"bundle": map[string]any{"x": json.Number("1")}}
		if !reflect.DeepEqual(res.b.Data, exp) {
			t.Errorf("expected data %v, got %v", exp, res.b.Data)
		}
		if len(res.warns) != 1 {
			t.Fatalf("expected 1 warning, got %v", res.warns)
		}
		for _, s := range []string{"bundle/.manifest", "is expected at the bundle root", "will fail to load in a future OPA release"} {
			if !strings.Contains(res.warns[0], s) {
				t.Errorf("expected warning to contain %q, got %q", s, res.warns[0])
			}
		}
	})

	t.Run("legacy accepts nested signatures and patch with one warning each", func(t *testing.T) {
		res := read([][2]string{
			{"/.manifest", `{}`},
			{"/sub/.signatures.json", `{"plugin":"other"}`},
		}, true, true)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.warns) != 1 || !strings.Contains(res.warns[0], "sub/.signatures.json") {
			t.Errorf("expected one signatures warning, got %v", res.warns)
		}

		res = read([][2]string{
			{"/.manifest", `{"roots": ["a"]}`},
			{"/sub/patch.json", `{"data": [{"op": "add", "path": "/a/b", "value": 1}]}`},
		}, true, false)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.warns) != 1 || !strings.Contains(res.warns[0], "sub/patch.json") {
			t.Errorf("expected one patch warning, got %v", res.warns)
		}
		if len(res.b.Patch.Data) != 1 {
			t.Errorf("expected patch to be decoded, got %v", res.b.Patch)
		}
	})

	t.Run("strict rejects nested signatures and patch", func(t *testing.T) {
		for _, f := range []string{"/sub/.signatures.json", "/sub/patch.json"} {
			res := read([][2]string{{"/.manifest", `{}`}, {f, `{}`}}, false, false)
			if res.err == nil || !strings.Contains(res.err.Error(), rootErr) {
				t.Errorf("%s: expected %q error, got %v", f, rootErr, res.err)
			}
		}
	})

	t.Run("suffix-named manifest is the manifest only in legacy mode", func(t *testing.T) {
		files := [][2]string{{"/foo.manifest", `{"revision": "rev1"}`}}

		res := read(files, false, false)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.b.Manifest.Revision != "" {
			t.Errorf("strict mode must ignore foo.manifest, got revision %q", res.b.Manifest.Revision)
		}

		res = read(files, true, false)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.b.Manifest.Revision != "rev1" {
			t.Errorf("legacy mode must read foo.manifest, got revision %q", res.b.Manifest.Revision)
		}
	})
}

func TestGenerateSignatureWasmModuleNamesFollowWriter(t *testing.T) {
	test.WithTempFS(map[string]string{
		"/dir//sub/.manifest":  `{}`,
		"/dir/sub/data.json":   `{"x": 1}`,
		"/dir/sub/policy.wasm": "wasm-module",
		"/dir/sub/p/plan.json": `{}`,
	}, func(root string) {
		loader := NewDirectoryLoader(filepath.Join(root, "dir") + "//sub/")
		b, err := NewCustomReader(loader).WithSkipBundleVerification(true).Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(b.WasmModules) != 1 {
			t.Fatalf("expected one wasm module, got %d", len(b.WasmModules))
		}

		if err := b.GenerateSignature(NewSigningConfig("secret", "HS256", ""), "foo", false); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := NewWriter(&buf).Write(b); err != nil {
			t.Fatal(err)
		}
		vc := NewVerificationConfig(map[string]*KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}, "", "", nil)
		if _, err := NewReader(&buf).WithBundleVerificationConfig(vc).Read(); err != nil {
			t.Fatalf("expected signed bundle to verify, got %v", err)
		}
	})
}

type closeCounter struct{ n *int }

func (c closeCounter) Close() error {
	*c.n++
	return nil
}

type closeTrackingLoader struct {
	files  [][2]string
	idx    int
	closes []*int
}

func (l *closeTrackingLoader) NextFile() (*Descriptor, error) {
	if l.idx >= len(l.files) {
		return nil, io.EOF
	}
	f := l.files[l.idx]
	l.idx++
	n := new(int)
	l.closes = append(l.closes, n)
	return NewDescriptor(f[0], f[0], strings.NewReader(f[1])).WithCloser(closeCounter{n}), nil
}

func (l *closeTrackingLoader) WithFilter(filter.LoaderFilter) DirectoryLoader { return l }
func (l *closeTrackingLoader) WithPathFormat(PathFormat) DirectoryLoader      { return l }
func (l *closeTrackingLoader) WithSizeLimitBytes(int64) DirectoryLoader       { return l }
func (l *closeTrackingLoader) WithFollowSymlinks(bool) DirectoryLoader        { return l }

func TestReadClosesAllDescriptors(t *testing.T) {
	tests := []struct {
		note       string
		files      [][2]string
		skipVerify bool
		wantErr    string
	}{
		{
			note:  "success",
			files: [][2]string{{"/data.json", `{}`}, {"/p.rego", "package p"}},
		},
		{
			note:    "file over size limit",
			files:   [][2]string{{"/data.json", `"longer than the limit"`}, {"/p.rego", "package p"}, {"/q.rego", "package q"}},
			wantErr: "exceeds configured size_limit_bytes",
		},
		{
			note:       "signatures file skipped",
			files:      [][2]string{{"/.signatures.json", `{}`}, {"/p.rego", "package p"}},
			skipVerify: true,
		},
		{
			note:    "signatures file not at root",
			files:   [][2]string{{"/p.rego", "package p"}, {"/x/.signatures.json", `{}`}},
			wantErr: "must be at the bundle root",
		},
		{
			note:    "patch decode error",
			files:   [][2]string{{"/p.rego", "package p"}, {"/patch.json", `[`}},
			wantErr: "bundle load failed on patch decode",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			l := &closeTrackingLoader{files: tc.files}
			_, err := NewCustomReader(l).WithSizeLimitBytes(16).WithSkipBundleVerification(tc.skipVerify).Read()
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
			for i, n := range l.closes {
				if *n != 1 {
					t.Errorf("descriptor %s closed %d times, expected once", tc.files[i][0], *n)
				}
			}
		})
	}
}

func TestReadFileClosesLazyFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.json")
	large := filepath.Join(dir, "large.json")
	if err := os.WriteFile(small, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		note    string
		path    string
		wantErr bool
	}{
		{note: "success", path: small},
		{note: "over size limit", path: large, wantErr: true},
		{note: "read error", path: dir}, // reading a directory fails on unix, not on windows
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			lf := newLazyFile(tc.path)
			_, err := readFile(NewDescriptor(tc.path, tc.path, lf).WithCloser(lf), 32)
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if lf.file == nil {
				t.Fatal("expected file to have been opened")
			}
			if err := lf.file.Close(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("expected file to be closed, Close returned: %v", err)
			}
		})
	}
}
