package compile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/internal/compiledrules"
	"github.com/open-policy-agent/opa/internal/debug"
	"github.com/open-policy-agent/opa/internal/file/archive"
	"github.com/open-policy-agent/opa/internal/ref"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/format"
	"github.com/open-policy-agent/opa/v1/ir"
	"github.com/open-policy-agent/opa/v1/loader"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/topdown"
	"github.com/open-policy-agent/opa/v1/util"
	"github.com/open-policy-agent/opa/v1/util/test"
)

func TestCompilerV1Module(t *testing.T) {

	files := map[string]string{
		"test.rego": `
			package test

			p contains x if {
				x = "a"
			}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root)

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			// Verify result is just bundle load.
			exp, err := loader.NewFileLoader().WithFS(fsys).AsBundle(root)
			if err != nil {
				panic(err)
			}

			err = exp.FormatModules(false)
			if err != nil {
				t.Fatal(err)
			}

			if !compiler.Bundle().Equal(*exp) {
				t.Fatalf("Expected:\n\n%v\n\nGot:\n\n%v", compiler.Bundle(), exp)
			}
		})
	}
}

func TestOrderedStringSet(t *testing.T) {
	var ss orderedStringSet
	result := ss.Append("a", "b", "b", "a", "e", "c", "e")
	if !slices.Equal(result, orderedStringSet{"a", "b", "e", "c"}) {
		t.Fatal(result)
	}
}

func TestCompilerInitErrors(t *testing.T) {

	ctx := t.Context()

	tests := []struct {
		note string
		c    *Compiler
		want error
	}{
		{
			note: "bad target",
			c:    New().WithTarget("deadbeef"),
			want: errors.New("invalid target \"deadbeef\""),
		},
		{
			note: "optimizations require entrypoint",
			c:    New().WithOptimizationLevel(1),
			want: errors.New("bundle optimizations require at least one entrypoint"),
		},
		{
			note: "wasm compilation requires at least one entrypoint",
			c:    New().WithTarget("wasm"),
			want: errors.New("wasm compilation requires at least one entrypoint"),
		},
		{
			note: "plan compilation requires at least one entrypoint",
			c:    New().WithTarget("plan"),
			want: errors.New("plan compilation requires at least one entrypoint"),
		},
		{
			note: "unsupported plan format",
			c:    New().WithPlanFormat("xml"),
			want: fmt.Errorf("unsupported plan format %q (want one of %v)", "xml", PlanFormats),
		},
		{
			note: "plan format requires plan target",
			c:    New().WithPlanFormat(PlanFormatProto),
			want: fmt.Errorf("plan format %q is only valid with target %q", PlanFormatProto, TargetPlan),
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			err := tc.c.Build(ctx)
			if err == nil {
				t.Fatal("expected error")
			} else if err.Error() != tc.want.Error() {
				t.Fatalf("expected %v but got %v", tc.want, err)
			}
		})
	}

}

func TestCompilerLoadError(t *testing.T) {

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(nil, useMemoryFS, func(root string, fsys fs.FS) {

			err := New().
				WithFS(fsys).
				WithPaths(path.Join(root, "does-not-exist")).
				Build(t.Context())
			if err == nil {
				t.Fatal("expected failure")
			}
		})
	}
}

func TestCompilerLoadAsBundleSuccess(t *testing.T) {

	ctx := t.Context()
	rv := strconv.Itoa(ast.DefaultRegoVersion.Int())

	files := map[string]string{
		"b1/.manifest": `{"roots": ["b1"], "rego_version": ` + rv + `}`,
		"b1/test.rego": `
			package b1.test
			import rego.v1

			p = 1`,
		"b1/data.json": `
			{"b1": {"k": "v"}}`,
		"b2/.manifest": `{"roots": ["b2"], "rego_version": ` + rv + `}`,
		"b2/data.json": `
			{"b2": {"k2": "v2"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			root1 := path.Join(root, "b1")
			root2 := path.Join(root, "b2")

			compiler := New().
				WithFS(fsys).
				WithPaths(root1, root2).
				WithAsBundle(true)

			err := compiler.Build(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// Verify result is just merger of two bundles.
			a, err := loader.NewFileLoader().WithFS(fsys).AsBundle(root1)
			if err != nil {
				panic(err)
			}

			b, err := loader.NewFileLoader().WithFS(fsys).AsBundle(root2)
			if err != nil {
				panic(err)
			}

			// Merged bundles are placed under the path they were given.
			for i := range a.Modules {
				a.Modules[i].URL = path.Join("/", filepath.ToSlash(root1), a.Modules[i].RelativePath)
			}
			for i := range b.Modules {
				b.Modules[i].URL = path.Join("/", filepath.ToSlash(root2), b.Modules[i].RelativePath)
			}

			exp, err := bundle.Merge([]*bundle.Bundle{a, b})
			if err != nil {
				panic(err)
			}

			err = exp.FormatModules(false)
			if err != nil {
				t.Fatal(err)
			}

			if !compiler.bundle.Equal(*exp) {
				t.Fatalf("expected:\n\n%v\n\nbut got:\n\n%v", exp, compiler.bundle)
			}

			expRoots := []string{"b1", "b2"}
			expManifest := bundle.Manifest{
				Roots: &expRoots,
			}
			expManifest.SetRegoVersion(ast.DefaultRegoVersion)

			if !compiler.bundle.Manifest.Equal(expManifest) {
				t.Fatalf("expected %v but got %v", compiler.bundle.Manifest, expManifest)
			}
		})
	}
}

func TestCompilerLoadAsBundleWithBundleRegoVersion(t *testing.T) {
	tests := []struct {
		note    string
		files   map[string]string
		expErrs []string
	}{
		{
			note: "No bundle rego version (default version)",
			files: map[string]string{
				".manifest": `{}`,
				"test.rego": `package test
import rego.v1
p[1] if {
	input.x == 2
}`,
			},
		},
		{
			note: "v0 bundle rego version",
			files: map[string]string{
				".manifest": `{"rego_version": 0}`,
				"test.rego": `package test
p[1] {
	input.x == 2
}`,
			},
		},
		{
			note: "v0 bundle rego version, missing keyword imports",
			files: map[string]string{
				".manifest": `{"rego_version": 0}`,
				"test.rego": `package test
p contains 1 if {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_parse_error: var cannot be used for rule name",
				"rego_parse_error: number cannot be used for rule name",
			},
		},
		{
			note: "v1 bundle rego version",
			files: map[string]string{
				".manifest": `{"rego_version": 1}`,
				"test.rego": `package test
p contains 1 if {
	input.x == 2
}`,
			},
		},
		{
			note: "v1 bundle rego version, no keywords",
			files: map[string]string{
				".manifest": `{"rego_version": 1}`,
				"test.rego": `package test
p[1] {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_parse_error: `if` keyword is required before rule body",
				"rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note: "v1 bundle rego version, duplicate imports",
			files: map[string]string{
				".manifest": `{"rego_version": 1}`,
				"test.rego": `package test
import data.foo
import data.foo

p contains 1 if {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_compile_error: import must not shadow import data.foo",
			},
		},
		// file overrides
		{
			note: "v0 bundle rego version, v1 file override",
			files: map[string]string{
				".manifest": `{
	"rego_version": 0,
	"file_rego_versions": {
		"*/test2.rego": 1
	}
}`,
				"test1.rego": `package test
p["A"] {
	input.x == 1
}`,
				"test2.rego": `package test
p contains "B" if {
	input.x == 2
}`,
			},
		},
		{
			note: "v0 bundle rego version, v1 file override, missing file",
			files: map[string]string{
				".manifest": `{
	"rego_version": 0,
	"file_rego_versions": {
		"*/test2.rego": 1
	}
}`,
				"test1.rego": `package test
p["A"] {
	input.x == 1
}`,
			},
		},
		{
			note: "v0 bundle rego version, v1 file override, no keywords",
			files: map[string]string{
				".manifest": `{
	"rego_version": 0,
	"file_rego_versions": {
		"*/test2.rego": 1
	}
}`,
				"test1.rego": `package test
p["A"] {
	input.x == 1
}`,
				"test2.rego": `package test
p["B"] {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_parse_error: `if` keyword is required before rule body",
				"rego_parse_error: `contains` keyword is required for partial set rules",
			},
		},
		{
			note: "v0 bundle rego version, v1 file override, duplicate imports",
			files: map[string]string{
				".manifest": `{
	"rego_version": 0,
	"file_rego_versions": {
		"*/test2.rego": 1
	}
}`,
				"test1.rego": `package test
p["A"] {
	input.x == 1
}`,
				"test2.rego": `package test
import data.foo
import data.foo

p contains "B" if {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_compile_error: import must not shadow import data.foo",
			},
		},
		{
			note: "v1 bundle rego version, v0 file override",
			files: map[string]string{
				".manifest": `{
	"rego_version": 1,
	"file_rego_versions": {
		"*/test1.rego": 0
	}
}`,
				"test1.rego": `package test
p["A"] {
	input.x == 1
}`,
				"test2.rego": `package test
p contains "B" if {
	input.x == 2
}`,
			},
		},
		{
			note: "v1 bundle rego version, v0 file override, no import",
			files: map[string]string{
				".manifest": `{
	"rego_version": 1,
	"file_rego_versions": {
		"*/test1.rego": 0
	}
}`,
				"test1.rego": `package test
p contains "A" if {
	input.x == 1
}`,
				"test2.rego": `package test
p contains "B" if {
	input.x == 2
}`,
			},
			expErrs: []string{
				"rego_parse_error: var cannot be used for rule name",
				"rego_parse_error: string cannot be used for rule name",
			},
		},
	}

	bundleTypeCases := []struct {
		note string
		tar  bool
	}{
		{
			"bundle dir", false,
		},
		{
			"bundle tar", true,
		},
	}

	for _, bundleType := range bundleTypeCases {
		for _, tc := range tests {
			ctx := t.Context()
			t.Run(fmt.Sprintf("%s, %s", bundleType.note, tc.note), func(t *testing.T) {
				files := map[string]string{}
				if bundleType.tar {
					files["bundle.tar"] = ""
				} else {
					maps.Copy(files, tc.files)
				}

				test.WithTestFS(tc.files, false, func(root string, fsys fs.FS) {
					var path string
					if bundleType.tar {
						path = filepath.Join(root, "bundle.tar.gz")
						files := make([][2]string, 0, len(tc.files))
						for k, v := range tc.files {
							files = append(files, [2]string{k, v})
						}
						buf := archive.MustWriteTarGz(files)

						bf, err := os.Create(path)
						if err != nil {
							t.Fatalf("Unexpected error: %v", err)
						}

						_, err = bf.Write(buf.Bytes())
						if err != nil {
							t.Fatalf("Unexpected error: %v", err)
						}
					} else {
						path = root
					}

					compiler := New().
						WithFS(fsys).
						WithPaths(path).
						WithAsBundle(true)

					err := compiler.Build(ctx)

					if len(tc.expErrs) > 0 {
						if err == nil {
							t.Fatal("expected error, got none")
						}
						for _, expErr := range tc.expErrs {
							if !strings.Contains(err.Error(), expErr) {
								t.Fatalf("expected error to contain:\n\n%s\n\ngot:\n\n%v", expErr, err)
							}
						}
					} else if err != nil {
						t.Fatal(err)
					}
				})
			})
		}
	}
}

func TestCompilerBundleMergeWithBundleRegoVersion(t *testing.T) {
	regoV0 := ast.RegoV0.Int()
	regoV1 := ast.RegoV1.Int()
	regoV2 := ast.RegoV2.Int()
	regoDef := ast.RegoV1.Int()

	tests := []struct {
		note                 string
		bundles              []*bundle.Bundle
		regoVersion          ast.RegoVersion
		expGlobalRegoVersion *int
		expFileRegoVersions  map[string]int
	}{
		{
			note: "single bundle, no bundle rego version (default version)",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots: &[]string{"a"},
					},
					Data:    map[string]any{},
					Modules: []bundle.ModuleFile{},
				},
			},
			expGlobalRegoVersion: &regoDef,
			expFileRegoVersions:  map[string]int{},
		},
		{
			note: "single bundle, global rego version",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV1,
					},
					Data:    map[string]any{},
					Modules: []bundle.ModuleFile{},
				},
			},
			expGlobalRegoVersion: &regoV1,
			expFileRegoVersions:  map[string]int{},
		},
		{
			note: "no global rego versions",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots: &[]string{"a"},
					},
					Data:    map[string]any{},
					Modules: []bundle.ModuleFile{},
				},
				{
					Manifest: bundle.Manifest{
						Roots: &[]string{"b"},
					},
					Data:    map[string]any{},
					Modules: []bundle.ModuleFile{},
				},
			},
			regoVersion:          ast.RegoV1,
			expGlobalRegoVersion: &regoV1,
		},
		{
			note: "global rego versions, v1 bundles, v0 provided",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV1,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
					},
				},
			},
			regoVersion: ast.RegoV0,
			// global rego-version in bundles are dropped in favor of the provided rego-version
			expGlobalRegoVersion: &regoV0,
			expFileRegoVersions: map[string]int{
				"/a/test1.rego": 1,
				"/b/test1.rego": 1,
			},
		},
		{
			note: "global rego versions, v0 bundles, v1 provided",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV0,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV0,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
					},
				},
			},
			regoVersion: ast.RegoV1,
			// global rego-version in bundles are dropped in favor of the provided rego-version
			expGlobalRegoVersion: &regoV1,
			expFileRegoVersions: map[string]int{
				"/a/test1.rego": 0,
				"/b/test1.rego": 0,
			},
		},
		{
			note: "different global rego versions",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV0,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
					},
				},
			},
			regoVersion: ast.RegoV0,
			// global rego-version in bundles are dropped in favor of the provided rego-version
			expGlobalRegoVersion: &regoV0,
			expFileRegoVersions: map[string]int{
				"/b/test1.rego": 1,
			},
		},
		{
			note: "different global rego versions, per-file overrides",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV1,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
						{
							Path:         "a/test2.rego",
							URL:          "a/test2.rego",
							RelativePath: "/test2.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
						FileRegoVersions: map[string]int{
							"/test1.rego": 0,
						},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							// we don't expect this file to get an individual rego-version in the result, as
							// it has the same rego-version as the global rego-version
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
						{
							Path:         "b/test2.rego",
							URL:          "b/test2.rego",
							RelativePath: "/test2.rego",
							Raw:          []byte("package b"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						RegoVersion: &regoV0,
						Roots:       &[]string{"c"},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						// we don't expect these files to get individual rego-versions in the result,
						// as they have the same rego-version as the global rego-version
						{
							Path:         "c/test1.rego",
							URL:          "c/test1.rego",
							RelativePath: "test1.rego",
							Raw:          []byte("package c"),
						},
						{
							Path:         "c/test2.rego",
							URL:          "c/test2.rego",
							RelativePath: "test2.rego",
							Raw:          []byte("package c"),
						},
					},
				},
			},
			regoVersion: ast.RegoV0,
			// global rego-version in bundles are dropped in favor of the provided rego-version
			expGlobalRegoVersion: &regoV0,
			// rego-versions is expected for all modules with different rego-version than the global rego-version
			expFileRegoVersions: map[string]int{
				"/a/test1.rego": 1,
				"/a/test2.rego": 1,
				"/b/test2.rego": 1,
			},
		},
		{
			note: "v1 and v2 bundles, merged as v1",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV2,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
						FileRegoVersions: map[string]int{
							"/test1.rego": 2,
						},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
						{
							Path:         "b/test2.rego",
							URL:          "b/test2.rego",
							RelativePath: "/test2.rego",
							Raw:          []byte("package b"),
						},
					},
				},
			},
			regoVersion:          ast.RegoV1,
			expGlobalRegoVersion: &regoV1,
			// every v2 module, whether from the global or a per-file rego-version, gets an override
			expFileRegoVersions: map[string]int{
				"/a/test1.rego": 2,
				"/b/test1.rego": 2,
			},
		},
		{
			note: "v1 and v2 bundles, merged as v2",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV2,
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "a/test1.rego",
							URL:          "a/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
						FileRegoVersions: map[string]int{
							"/test1.rego": 2,
						},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path:         "b/test1.rego",
							URL:          "b/test1.rego",
							RelativePath: "/test1.rego",
							Raw:          []byte("package b"),
						},
						{
							Path:         "b/test2.rego",
							URL:          "b/test2.rego",
							RelativePath: "/test2.rego",
							Raw:          []byte("package b"),
						},
					},
				},
			},
			regoVersion:          ast.RegoV2,
			expGlobalRegoVersion: &regoV2,
			expFileRegoVersions: map[string]int{
				"/b/test2.rego": 1,
			},
		},
		{
			note: "glob per-file overrides",
			bundles: []*bundle.Bundle{
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"a"},
						RegoVersion: &regoV0,
						FileRegoVersions: map[string]int{
							"a/*": 1,
						},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path: "a/foo/test.rego",
							URL:  "a/foo/test.rego",
							Raw:  []byte("package a"),
						},
						{
							Path: "a/bar/test.rego",
							URL:  "a/bar/test.rego",
							Raw:  []byte("package a"),
						},
						{
							Path: "a/baz/test.rego",
							URL:  "a/baz/test.rego",
							Raw:  []byte("package a"),
						},
					},
				},
				{
					Manifest: bundle.Manifest{
						Roots:       &[]string{"b"},
						RegoVersion: &regoV1,
						FileRegoVersions: map[string]int{
							// glob should not affect files with matching path in the other bundle
							"*/bar/*": 0,
						},
					},
					Data: map[string]any{},
					Modules: []bundle.ModuleFile{
						{
							Path: "b/foo/test.rego",
							URL:  "b/foo/test.rego",
							Raw:  []byte("package b"),
						},
						{
							Path: "b/bar/test.rego",
							URL:  "b/bar/test.rego",
							Raw:  []byte("package b"),
						},
						{
							Path: "b/baz/test.rego",
							URL:  "b/baz/test.rego",
							Raw:  []byte("package b"),
						},
					},
				},
			},
			regoVersion:          ast.RegoV0,
			expGlobalRegoVersion: &regoV0,
			expFileRegoVersions: map[string]int{
				"/a/foo/test.rego": 1,
				"/a/bar/test.rego": 1,
				"/a/baz/test.rego": 1,
				"/b/foo/test.rego": 1,
				"/b/baz/test.rego": 1,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			for _, b := range tc.bundles {
				b.Manifest.Init()
				for i, m := range b.Modules {
					b.Modules[i].Parsed = ast.MustParseModule(string(m.Raw))
				}
			}

			result, err := bundle.MergeWithRegoVersion(tc.bundles, tc.regoVersion, false)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			compareRegoVersions(t, tc.expGlobalRegoVersion, result.Manifest.RegoVersion)

			if !maps.Equal(tc.expFileRegoVersions, result.Manifest.FileRegoVersions) {
				t.Fatalf("expected file rego versions to be:\n\n%v\n\nbut got:\n\n%v", tc.expFileRegoVersions, result.Manifest.FileRegoVersions)
			}
		})
	}
}

func compareRegoVersions(t *testing.T, exp, act *int) {
	t.Helper()
	if exp == nil {
		if act != nil {
			t.Errorf("expected no rego version, but got %v", *act)
		}
	} else {
		if act == nil {
			t.Errorf("expected rego version to be %v, but got none", *exp)
		} else if *act != *exp {
			t.Errorf("expected rego version to be %v, but got %v", *exp, *act)
		}
	}
}

func TestCompilerLoadAsBundleMergeError(t *testing.T) {

	ctx := t.Context()

	// Omit manifests (defaulting to '') to trigger a merge error
	files := map[string]string{
		"b1/test.rego": `
			package b1.test

			p = 1`,
		"b1/data.json": `
			{"b1": {"k": "v"}}`,
		"b2/data.json": `
			{"b2": {"k2": "v2"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			root1 := path.Join(root, "b1")
			root2 := path.Join(root, "b2")

			compiler := New().
				WithFS(fsys).
				WithPaths(root1, root2).
				WithAsBundle(true)

			err := compiler.Build(ctx)
			if err == nil || err.Error() != "bundle merge failed: manifest has overlapped roots: '' and ''" {
				t.Fatal(err)
			}
		})
	}
}

func TestCompilerLoadFilesystem(t *testing.T) {

	files := map[string]string{
		"test.rego": `
			package b1.test

			p = 1`,
		"data.json": `
			{"b1": {"k": "v"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root)

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			// Verify result is just bundle load.
			exp, err := loader.NewFileLoader().WithFS(fsys).AsBundle(root)
			if err != nil {
				panic(err)
			}

			err = exp.FormatModules(false)
			if err != nil {
				t.Fatal(err)
			}

			if !compiler.bundle.Equal(*exp) {
				t.Fatalf("Expected:\n\n%v\n\nGot:\n\n%v", compiler.bundle, exp)
			}
		})
	}
}

func TestCompilerLoadFilesystemWithEnablePrintStatementsFalse(t *testing.T) {
	files := map[string]string{
		"test.rego": `
			package test
			import rego.v1

			allow if { print(1) }
		`,
		"data.json": `
			{"b1": {"k": "v"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").WithEntrypoints("test/allow").
				WithEnablePrintStatements(false)

			if err := compiler.Build(t.Context()); err != nil {
				t.Fatal(err)
			}

			bundle := compiler.Bundle()

			if strings.Contains(string(bundle.PlanModules[0].Raw), "internal.print") {
				t.Fatalf("output different than expected:\n\ngot: %v\n\nfound: internal.print", string(bundle.PlanModules[0].Raw))
			}
		})
	}
}

func TestCompilerLoadFilesystemWithEnablePrintStatementsTrue(t *testing.T) {
	files := map[string]string{
		"test.rego": `
			package test
			import rego.v1

			allow if { print(1) }
		`,
		"data.json": `
			{"b1": {"k": "v"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("test/allow").
				WithEnablePrintStatements(true)

			if err := compiler.Build(t.Context()); err != nil {
				t.Fatal(err)
			}

			bundle := compiler.Bundle()

			if !strings.Contains(string(bundle.PlanModules[0].Raw), "internal.print") {
				t.Fatalf("output different than expected:\n\ngot: %v\n\nmissing: internal.print", string(bundle.PlanModules[0].Raw))
			}
		})
	}
}

func TestCompilerProtoPlanIsDeterministic(t *testing.T) {
	files := map[string]string{
		"test.rego": `
			package test
			import rego.v1

			allow if { input.user == "alice" }
			deny  if { input.user == "mallory" }
		`,
	}

	// Single root keeps Static.Files (source paths) stable across builds.
	test.WithTempFS(files, func(root string) {
		build := func() []byte {
			compiler := New().
				WithPaths(root).
				WithTarget(TargetPlan).
				WithPlanFormat(PlanFormatProto).
				WithEntrypoints("test/allow", "test/deny")
			if err := compiler.Build(t.Context()); err != nil {
				t.Fatal(err)
			}
			return append([]byte(nil), compiler.Bundle().PlanModules[0].Raw...)
		}

		a := build()
		b := build()
		if !bytes.Equal(a, b) {
			t.Fatalf("plan.pb bytes differ across builds (len %d vs %d)", len(a), len(b))
		}
	})
}

func TestCompilerLoadHonorsFilter(t *testing.T) {
	files := map[string]string{
		"test.rego": `
			package b1.test

			p = 1`,
		"data.json": `
			{"b1": {"k": "v"}}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithFilter(func(abspath string, _ os.FileInfo, _ int) bool {
					return strings.HasSuffix(abspath, ".json")
				})

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.Data) > 0 {
				t.Fatal("expected no data to be loaded")
			}
		})
	}
}

func TestCompilerInputBundle(t *testing.T) {

	b := &bundle.Bundle{
		Modules: []bundle.ModuleFile{
			{
				URL:    "/foo.rego",
				Path:   "/foo.rego",
				Raw:    []byte("package test\np := 7"),
				Parsed: ast.MustParseModule("package test\np = 7"),
			},
		},
	}

	compiler := New().WithBundle(b)

	if err := compiler.Build(t.Context()); err != nil {
		t.Fatal(err)
	}

	exp := "package test\n\np := 7\n"

	if exp != string(compiler.Bundle().Modules[0].Raw) {
		t.Fatalf("expected module to have been formatted (output different than expected):\n\ngot: %v\n\nwant: %v", string(compiler.Bundle().Modules[0].Raw), exp)
	}
}

func TestCompilerInputInvalidBundle(t *testing.T) {

	b := &bundle.Bundle{
		Modules: []bundle.ModuleFile{
			{
				URL:    "/url",
				Path:   "/foo.rego",
				Raw:    []byte("package test\np = 0"),
				Parsed: ast.MustParseModule("package test\np = 0"),
			},
			{
				URL:    "/url",
				Path:   "/bar.rego",
				Raw:    []byte("package test\nq = 1"),
				Parsed: ast.MustParseModule("package test\nq = 1"),
			},
		},
	}

	compiler := New().WithBundle(b)

	if err := compiler.Build(t.Context()); err == nil {
		t.Fatal("duplicate module URL not detected")
	} else if err.Error() != "duplicate module URL: /url" {
		t.Fatal(err)
	}
}

func TestCompilerError(t *testing.T) {
	files := map[string]string{
		"test.rego": `
			package test
			import rego.v1
			default p := false
			p if { p }`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root)

			err := compiler.Build(t.Context())
			if err == nil {
				t.Fatal("expected error")
			}

			astErr, ok := err.(ast.Errors)
			if !ok || len(astErr) != 1 || astErr[0].Code != ast.RecursionErr {
				t.Fatal("unexpected error:", err)
			}
		})
	}
}

func TestCompilerOptimizationL1(t *testing.T) {

	files := map[string]string{
		"test.rego": `
			package test

			default p := false
			p if { q }
			q if { input.x = data.foo }`,
		"data.json": `
			{"foo": 1}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithRegoVersion(ast.RegoV1).
				WithFS(fsys).
				WithPaths(root).
				WithOptimizationLevel(1).
				WithEntrypoints("test/p")

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			optimizedExp := ast.MustParseModuleWithOpts(`
			package test

			default p = false
			p if { data.test.q = X; X }
			q if { input.x = 1 }
		`, ast.ParserOptions{RegoVersion: ast.RegoV1})

			// NOTE(tsandall): PE generates vars with wildcard prefix. Instead of
			// constructing the AST manually, just rewrite to the expected value
			// here. If this becomes a common pattern, we could refactor (e.g.,
			// allow caller to control var prefix, split into a reusable function,
			// etc.)
			_, err = ast.TransformVars(optimizedExp, func(x ast.Var) (ast.Value, error) {
				if x == ast.Var("X") {
					return ast.Var("$_term_1_01"), nil
				}
				return x, nil
			})
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.Modules) != 1 {
				t.Fatalf("expected 1 module but got: %v", compiler.bundle.Modules)
			}

			if !compiler.bundle.Modules[0].Parsed.Equal(optimizedExp) {
				t.Fatalf("expected optimized module to be:\n\n%v\n\ngot:\n\n%v", optimizedExp, compiler.bundle.Modules[0])
			}
		})
	}
}

func TestCompilerOptimizationL2(t *testing.T) {

	files := map[string]string{
		"test.rego": `
			package test
			default p := false
			p if { q }
			q if { input.x = data.foo }`,
		"data.json": `
			{"foo": 1}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithRegoVersion(ast.RegoV1).
				WithFS(fsys).
				WithPaths(root).
				WithOptimizationLevel(2).
				WithEntrypoints("test/p")

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			prunedExp := ast.MustParseModuleWithOpts(`
				package test
				q if { input.x = data.foo }`,
				ast.ParserOptions{RegoVersion: ast.RegoV1})

			optimizedExp := ast.MustParseModuleWithOpts(`
				package test
				default p = false
				p if { input.x = 1 }`,
				ast.ParserOptions{RegoVersion: ast.RegoV1})

			if len(compiler.bundle.Modules) != 2 {
				t.Fatalf("expected two modules but got: %v", compiler.bundle.Modules)
			}

			// Note: L2 optimized ModuleFile ordering in a bundle is non-deterministic...
			if !compiler.bundle.Modules[0].Parsed.Equal(prunedExp) {
				if !compiler.bundle.Modules[0].Parsed.Equal(optimizedExp) {
					t.Fatalf("expected optimized module to be:\n\n%v\n\ngot:\n\n%v", optimizedExp, compiler.bundle.Modules[0])
				}
				if !compiler.bundle.Modules[1].Parsed.Equal(prunedExp) {
					t.Fatalf("expected pruned module to be:\n\n%v\n\ngot:\n\n%v", prunedExp, compiler.bundle.Modules[1])
				}
			} else if !compiler.bundle.Modules[1].Parsed.Equal(optimizedExp) {
				t.Fatalf("expected optimized module to be:\n\n%v\n\ngot:\n\n%v", optimizedExp, compiler.bundle.Modules[1])
			}
		})
	}
}

func TestCompilerOptimizationWithConfiguredNamespace(t *testing.T) {

	files := map[string]string{
		"test.rego": `
			package test
			import rego.v1

			p if { not q }
			q if { k[input.a]; k[input.b] }  # generate a product that is not inlined
			k = {1,2,3}
		`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithOptimizationLevel(1).
				WithEntrypoints("test/p").
				WithPartialNamespace("custom")

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.Modules) != 2 {
				t.Fatalf("expected two modules but got: %v", len(compiler.bundle.Modules))
			}

			// The compiler will drop the rego.v1 import, so we need to affix the rego-version of the expected module to
			// v1, to have its string serialization include 'if'/'else' keywords but not the rego.v1 import.
			optimizedExp := ast.MustParseModuleWithOpts(`package custom
				__not1_0_2__ = true if { data.test.q = _; _ }`,
				ast.ParserOptions{RegoVersion: ast.RegoV1})

			if optimizedExp.String() != compiler.bundle.Modules[0].Parsed.String() {
				t.Fatalf("expected optimized module to be:\n\n%v\n\ngot:\n\n%v", optimizedExp, compiler.bundle.Modules[0])
			}

			expected := ast.MustParseModuleWithOpts(`package test
				k = {1, 2, 3} if { true }
				p = true if { not data.custom.__not1_0_2__ }
				q = true if { __local0__3 = input.a; data.test.k[__local0__3] = _; _; __local1__3 = input.b; data.test.k[__local1__3] = _; _ }`,
				ast.ParserOptions{RegoVersion: ast.RegoV1})

			if expected.String() != compiler.bundle.Modules[1].Parsed.String() {
				t.Fatalf("expected module to be:\n\n%v\n\ngot:\n\n%v", expected, compiler.bundle.Modules[1])
			}
		})
	}
}

func TestCompilerOptimizationWithGeneralRefs(t *testing.T) {
	tests := []struct {
		note       string
		entrypoint string
		files      map[string]string
		expected   []string
	}{
		{
			note: "special characters in ref term",
			files: map[string]string{
				"base.rego": `package base
allow["entity/slash"].action {
	action := "action"
	input.principal == input.entity
}`,
				"query.rego": `package query
main {
	data.base.allow[input.entity.type][input.action]
}`,
			},
			entrypoint: "query/main",
			expected: []string{
				`package base

allow["entity/slash"].action {
	input.principal = input.entity
}
`,
				`package query

main {
	__local1__1 = input.entity.type
	__local2__1 = input.action
	"entity/slash" = __local1__1
	"action" = __local2__1
	data.base.allow[__local1__1][__local2__1] = _term_1_21
	_term_1_21
}
`,
			},
		},
		{
			note:       "single rule (one key), no ref, no unknowns",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[r] {
	r := ["do", "re"][_]
}`,
			},
			expected: []string{
				`package test

p = __result__ {
	__result__ = {"do", "re"}
}
`,
			},
		},
		{
			note:       "single rule (one key), no ref, unknown in body",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[r] {
	r := ["do", "re"][_]
	input.x
}`,
			},
			expected: []string{
				`package test

p["do"] {
	input.x = _term_1_21
	_term_1_21
}

p["re"] {
	input.x = _term_1_21
	_term_1_21
}
`,
			},
		},
		{
			note:       "single rule (one key), no unknowns",
			entrypoint: "test/p/q",
			files: map[string]string{
				"test.rego": `package test
p.q[r] {
	r := ["do", "re"][_]
	input.x
}`,
			},
			expected: []string{
				`package test.p.q

do {
	input.x = _term_1_21
	_term_1_21
}

re {
	input.x = _term_1_21
	_term_1_21
}
`,
			},
		},
		{
			note:       "single rule, no unknowns",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[q][r] {
	q := ["foo", "bar"][_]
	r := ["do", "re"][_]
}`,
			},
			expected: []string{
				`package test

p = __result__ {
	__result__ = {"foo": {"do": true, "re": true}, "bar": {"do": true, "re": true}}
}
`,
			},
		},
		{
			note:       "single rule, unknown value",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[q][r] := s {
	q := ["foo", "bar"][_]
	r := ["do", "re"][_]
	s := input.x
}`,
			},
			expected: []string{
				`package test.p.foo

do = __local2__1 {
	__local2__1 = input.x
}

re = __local2__1 {
	__local2__1 = input.x
}
`,
				`package test.p.bar

do = __local2__1 {
	__local2__1 = input.x
}

re = __local2__1 {
	__local2__1 = input.x
}
`,
			},
		},
		{
			note:       "single rule, unknown key (first)",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[q][r] {
	q := input.x[_]
	r := ["do", "re"][_]
}`,
			},
			expected: []string{
				`package test

p[__local0__1].do {
	__local0__1 = input.x[_01]
}

p[__local0__1].re {
	__local0__1 = input.x[_01]
}
`,
			},
		},
		{
			note:       "single rule, unknown key (second)",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test
p[q][r] {
	q := ["foo", "bar"][_]
	r := input.x[_]
}`,
			},
			expected: []string{
				`package test.p

bar[__local1__1] = true {
	__local1__1 = input.x[_11]
}

foo[__local1__1] = true {
	__local1__1 = input.x[_11]
}
`,
			},
		},
		{
			note:       "regression test for #6338",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test

p {
	q[input.x][input.y]
}

q["foo/bar"][x] {
	x := "baz"
	input.x == 1
}`,
			},
			expected: []string{
				`package test

p {
	__local1__1 = input.x
	__local2__1 = input.y
	"foo/bar" = __local1__1
	data.test.q[__local1__1][__local2__1] = _term_1_21
	_term_1_21
}

q["foo/bar"].baz {
	input.x = 1
}
`,
			},
		},
		{
			note:       "regression test for #6339",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test

import future.keywords.in

p {
	q[input.x][input.y]
}

q[entity][action] {
	some action in ["show", "update"]
	some entity in ["pay", "roll"]
	input.z == 1
}`,
			},
			expected: []string{
				`package test

p {
	__local8__1 = input.x
	__local9__1 = input.y
	data.test.q[__local8__1][__local9__1] = _term_1_21
	_term_1_21
}
`,
				`package test.q.pay

show {
	input.z = 1
}

update {
	input.z = 1
}
`,
				`package test.q.roll

show {
	input.z = 1
}

update {
	input.z = 1
}
`,
			},
		},
		{
			note:       "not",
			entrypoint: "test/p",
			files: map[string]string{
				"test.rego": `package test

import future.keywords.in

p {
	not q[input.x][input.y]
}

q[entity][action] {
	some action in ["show", "update"]
	some entity in ["pay", "roll"]
	input.z == 1
}`,
			},
			expected: []string{
				`package partial

__not1_2_2__(__local8__1, __local9__1) {
	data.test.q[__local8__1][__local9__1] = _term_2_01
	_term_2_01
}
`,
				`package test

p {
	__local8__1 = input.x
	__local9__1 = input.y
	not data.partial.__not1_2_2__(__local8__1, __local9__1)
}
`,
				`package test.q.pay

show {
	input.z = 1
}

update {
	input.z = 1
}
`,
				`package test.q.roll

show {
	input.z = 1
}

update {
	input.z = 1
}
`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			for _, useMemoryFS := range []bool{false, true} {
				test.WithTestFS(tc.files, useMemoryFS, func(root string, fsys fs.FS) {

					caps := ast.CapabilitiesForThisVersion(ast.CapabilitiesRegoVersion(ast.RegoV0))
					caps.Features = []string{
						ast.FeatureRefHeadStringPrefixes,
						ast.FeatureRefHeads,
					}

					compiler := New().
						// In v1, the rego.v1 import is stripped from optimized modules, but in v0 it is not.
						// Therefore, we need to tie down the test modules to a specific version.
						WithRegoVersion(ast.RegoV0).
						WithFS(fsys).
						WithPaths(root).
						WithOptimizationLevel(1).
						WithEntrypoints(tc.entrypoint).
						WithCapabilities(caps)

					err := compiler.Build(t.Context())
					if err != nil {
						t.Fatal(err)
					}

					if len(compiler.bundle.Modules) != len(tc.expected) {
						t.Fatalf("expected %v modules but got: %v:\n\n%v",
							len(tc.expected), len(compiler.bundle.Modules), modulesToString(compiler.bundle.Modules))
					}

					actual := make(map[string]struct{})
					for _, m := range compiler.bundle.Modules {
						actual[string(m.Raw)] = struct{}{}
					}

					for _, e := range tc.expected {
						if _, ok := actual[e]; !ok {
							t.Fatalf("expected to find module:\n\n%v\n\nin bundle but got:\n\n%v",
								e, modulesToString(compiler.bundle.Modules))
						}
					}
				})
			}
		})
	}
}

func TestCompilerOptimizationSupportRegoVersion(t *testing.T) {
	tests := []struct {
		note                       string
		modulesRegoVersion         ast.RegoVersion
		noKeywordsInRefsCapability bool
		regoV1ImportCapable        bool
		entrypoint                 string
		files                      map[string]string
		expected                   []string
	}{
		{
			note:                "v0 module, rego.v1 capable",
			modulesRegoVersion:  ast.RegoV0,
			regoV1ImportCapable: true,
			entrypoint:          "test/p",
			files: map[string]string{
				"test.rego": `package test
p {
    input.x == 1
}`,
			},
			expected: []string{
				`package test

import rego.v1

p if {
	input.x = 1
}
`,
			},
		},
		{
			note:                "v0 module, rego.v1 capable, rule name conflict with keyword",
			modulesRegoVersion:  ast.RegoV0,
			regoV1ImportCapable: true,
			entrypoint:          "test/contains",
			files: map[string]string{
				"test.rego": `package test
contains {
    input.x == 1
}`,
			},
			// rego.v1 import not used, since rule name conflicts with future keyword
			expected: []string{
				`package test

contains {
	input.x = 1
}
`,
			},
		},
		{
			note:                "v0 module, rego.v1 capable, import conflict with keyword",
			modulesRegoVersion:  ast.RegoV0,
			regoV1ImportCapable: true,
			entrypoint:          "test/p",
			files: map[string]string{
				"test.rego": `package test
import data.foo.contains

p {
    input.x == contains
}`,
				"foo.rego": `package foo
contains := 2 {
	input.a == input.b
}`,
			},
			// rego.v1 import used for data.test, since complete ref to data.foo.contains is used locally without original import
			expected: []string{
				`package test

import rego.v1

p if {
	data.foo.contains = input.x
}
`,
				`package foo

contains = 2 {
	input.a = input.b
}
`,
			},
		},
		{
			note:                       "v0 module, rego.v1 capable, import conflict with keyword, no capability",
			modulesRegoVersion:         ast.RegoV0,
			noKeywordsInRefsCapability: true,
			regoV1ImportCapable:        true,
			entrypoint:                 "test/p",
			files: map[string]string{
				"test.rego": `package test
import data.foo.contains

p {
    input.x == contains
}`,
				"foo.rego": `package foo
contains := 2 {
	input.a == input.b
}`,
			},
			// rego.v1 import used for data.test, since complete ref to data.foo.contains is used locally without original import
			expected: []string{
				`package test

import rego.v1

p if {
	data.foo["contains"] = input.x
}
`,
				`package foo

contains = 2 {
	input.a = input.b
}
`,
			},
		},
		{
			note:                "v0 module, rego.v1 capable, rule ref conflict with keyword",
			modulesRegoVersion:  ast.RegoV0,
			regoV1ImportCapable: true,
			entrypoint:          "test/contains",
			files: map[string]string{
				"test.rego": `package test
contains[input.x][input.y] {
    input.z == 1
}`,
			},
			// rego.v1 import not used, since leading var in rule ref conflicts with future keyword
			expected: []string{
				`package test

contains[__local0__1][__local1__1] {
	input.z = 1
	__local0__1 = input.x
	__local1__1 = input.y
}
`,
			},
		},
		{
			note:                "v0 module, not rego.v1 capable",
			modulesRegoVersion:  ast.RegoV0,
			regoV1ImportCapable: false,
			entrypoint:          "test/p",
			files: map[string]string{
				"test.rego": `package test
p {
    input.x == 1
}`,
			},
			expected: []string{
				`package test

p {
	input.x = 1
}
`,
			},
		},
		{
			note:                "v0-compat_v1 module, rego.v1 capable",
			modulesRegoVersion:  ast.RegoV0CompatV1,
			regoV1ImportCapable: true,
			entrypoint:          "test/p",
			files: map[string]string{
				"test.rego": `package test

import rego.v1

p if {
    input.x == 1
}`,
			},
			expected: []string{
				`package test

import rego.v1

p if {
	input.x = 1
}
`,
			},
		},
		{
			note:                "v1 module, rego.v1 capable",
			modulesRegoVersion:  ast.RegoV1,
			regoV1ImportCapable: true,
			entrypoint:          "test/p",
			files: map[string]string{
				"test.rego": `package test
p if {
    input.x == 1
}`,
			},
			expected: []string{
				`package test

p if {
	input.x = 1
}
`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			test.WithTestFS(tc.files, true, func(root string, fsys fs.FS) {
				capabilities := ast.CapabilitiesForThisVersion()
				capabilities.Features = []string{
					ast.FeatureRefHeadStringPrefixes,
					ast.FeatureRefHeads,
				}
				if tc.modulesRegoVersion == ast.RegoV1 {
					capabilities.Features = append(capabilities.Features, ast.FeatureRegoV1)
				}
				if tc.regoV1ImportCapable {
					capabilities.Features = append(capabilities.Features, ast.FeatureRegoV1Import)
				}
				if !tc.noKeywordsInRefsCapability {
					capabilities.Features = append(capabilities.Features, ast.FeatureKeywordsInRefs)
				}

				compiler := New().
					WithCapabilities(capabilities).
					WithRegoVersion(tc.modulesRegoVersion).
					WithFS(fsys).
					WithPaths(root).
					WithOptimizationLevel(1).
					WithEntrypoints(tc.entrypoint)

				err := compiler.Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}

				if len(compiler.bundle.Modules) != len(tc.expected) {
					t.Fatalf("expected %v modules but got: %v:\n\n%v",
						len(tc.expected), len(compiler.bundle.Modules), modulesToString(compiler.bundle.Modules))
				}

				actual := make(map[string]struct{})
				for _, m := range compiler.bundle.Modules {
					actual[string(m.Raw)] = struct{}{}
				}

				for _, e := range tc.expected {
					if _, ok := actual[e]; !ok {
						t.Fatalf("expected to find module:\n\n%v\n\nin bundle but got:\n\n%v",
							e, modulesToString(compiler.bundle.Modules))
					}
				}
			})
		})
	}
}

func TestCompilerOptimizationV0SupportRuleLocations(t *testing.T) {
	files := map[string]string{
		"a.rego": `package x
import rego.v1
r[k] if { some k in input.ks }
`,
		"main.rego": `package x
contains[y] { y := input.ys[_] }
allow { r[input.k] == true; contains[input.y] }
`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		buf := bytes.NewBuffer(nil)
		compiler := New().
			WithRegoVersion(ast.RegoV0).
			WithFS(fsys).
			WithPaths(root).
			WithOptimizationLevel(1).
			WithEntrypoints("x/allow").
			WithOutput(buf)
		if err := compiler.Build(t.Context()); err != nil {
			t.Fatal(err)
		}

		b, err := bundle.NewReader(buf).WithRegoVersion(ast.RegoV0).Read()
		if err != nil {
			t.Fatal(err)
		}

		rs, err := rego.New(
			rego.Query("data.x.allow"),
			rego.ParsedBundle("bundle.tar.gz", &b),
			rego.Input(map[string]any{
				"ks": []string{"a"},
				"k":  "a",
				"ys": []string{"z"},
				"y":  "z",
			}),
			rego.SetRegoVersion(ast.RegoV0),
		).Eval(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(rs) != 1 || len(rs[0].Expressions) != 1 || rs[0].Expressions[0].Value != true {
			t.Fatalf("expected data.x.allow to be true, got %v", rs)
		}
	})
}

func modulesToString(modules []bundle.ModuleFile) string {
	var buf bytes.Buffer
	for i, m := range modules {
		buf.WriteString(strconv.Itoa(i))
		buf.WriteString(":\n")
		buf.Write(m.Raw)
		buf.WriteString("\n\n")
	}
	return buf.String()
}

// NOTE(sr): we override this to not depend on build tags in tests
func wasmABIVersions(vs ...ast.WasmABIVersion) *ast.Capabilities {
	caps := ast.CapabilitiesForThisVersion()
	caps.WasmABIVersions = vs
	return caps
}

func TestCompilerWasmTarget(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = 7
		q = p+1`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test/p", "test/q").
				WithCapabilities(wasmABIVersions(ast.WasmABIVersion{Version: 1}))
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) == 0 {
				t.Fatal("expected to find compiled wasm module")
			}

			if len(compiler.bundle.Wasm) != 0 {
				t.Error("expected NOT to find deprecated bundle `Wasm` value")
			}

			ensureEntrypointRemoved(t, compiler.bundle, "test/p")
		})
	}
}

// If we're building a wasm bundle, and the `opa` binary we use to do that
// does not support wasm _itself_, then it shouldn't bother.
func TestCompilerWasmTargetWithCapabilitiesUnset(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = 7
		q = p+1`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test/p", "test/q")
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
		})
	}
}

func TestCompilerWasmTargetWithCapabilitiesMismatch(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = 7
		q = p+1`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			for note, wabis := range map[string][]ast.WasmABIVersion{
				"none":     {},
				"mismatch": {{Version: 0}, {Version: 1, Minor: 2000}},
			} {
				t.Run(note, func(t *testing.T) {
					caps := ast.CapabilitiesForThisVersion()
					caps.WasmABIVersions = wabis
					compiler := New().
						WithFS(fsys).
						WithPaths(root).
						WithTarget("wasm").
						WithEntrypoints("test/p", "test/q").
						WithCapabilities(caps)
					err := compiler.Build(t.Context())
					if err == nil {
						t.Fatal("expected err, got nil")
					}
				})
			}
		})
	}
}

func TestCompilerWasmTargetMultipleEntrypoints(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p := true`,
		"policy.rego": `package policy

		authz := true`,
		"mask.rego": `package system.log
		import rego.v1

		mask contains "/input/password"`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test/p", "policy/authz").
				WithCapabilities(wasmABIVersions(ast.WasmABIVersion{Version: 1}))
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) != 1 {
				t.Fatalf("expected 1 Wasm modules, got: %d", len(compiler.bundle.WasmModules))
			}

			expManifest := bundle.Manifest{}
			expManifest.Init()
			expManifest.SetRegoVersion(ast.DefaultRegoVersion)
			expManifest.WasmResolvers = []bundle.WasmResolver{
				{
					Entrypoint: "test/p",
					Module:     "/policy.wasm",
				},
				{
					Entrypoint: "policy/authz",
					Module:     "/policy.wasm",
				},
			}

			if !compiler.bundle.Manifest.Equal(expManifest) {
				t.Fatalf("\nExpected manifest: %+v\nGot: %+v\n", expManifest, compiler.bundle.Manifest)
			}

			ensureEntrypointRemoved(t, compiler.bundle, "test/p")
			ensureEntrypointRemoved(t, compiler.bundle, "policy/authz")
		})
	}
}

func TestCompilerWasmTargetAnnotations(t *testing.T) {
	files := map[string]string{
		"test.rego": `
# METADATA
# title: My test package
package test

# METADATA
# title: My P rule
# entrypoint: true
p = true`,
		"policy.rego": `
package policy

# METADATA
# title: All my Q rules
# scope: document

# METADATA
# title: My Q rule
q = true`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test", "policy/q").
				WithRegoAnnotationEntrypoints(true)

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) != 1 {
				t.Fatalf("expected 1 Wasm modules, got: %d", len(compiler.bundle.WasmModules))
			}

			expWasmResolvers := []bundle.WasmResolver{
				{
					Entrypoint: "test",
					Module:     "/policy.wasm",
				},
				{
					Entrypoint: "policy/q",
					Module:     "/policy.wasm",
					Annotations: []*ast.Annotations{
						{
							Title: "All my Q rules",
							Scope: "document",
						},
						{
							Title: "My Q rule",
							Scope: "rule",
						},
					},
				},
				{
					Entrypoint: "test/p",
					Module:     "/policy.wasm",
					Annotations: []*ast.Annotations{
						{
							Title:      "My P rule",
							Scope:      "document",
							Entrypoint: true,
						},
					},
				},
			}

			if len(expWasmResolvers) != len(compiler.bundle.Manifest.WasmResolvers) {
				t.Fatalf("\nExpected WasmResolvers:\n  %+v\nGot:\n  %+v\n", expWasmResolvers, compiler.bundle.Manifest.WasmResolvers)
			}

			for i, expWasmResolver := range expWasmResolvers {
				if !expWasmResolver.Equal(&compiler.bundle.Manifest.WasmResolvers[i]) {
					t.Fatalf("WasmResolver at index %v mismatch\n\nExpected WasmResolvers:\n  %+v\nGot:\n  %+v\n",
						i, expWasmResolvers, compiler.bundle.Manifest.WasmResolvers)
				}
			}
		})
	}
}

func TestCompilerWasmTargetAnnotationEntrypointEscapesSlash(t *testing.T) {
	files := map[string]string{
		"test.rego": `
package has["weird/package"].but

# METADATA
# entrypoint: true
it_is := true`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		compiler := New().
			WithFS(fsys).
			WithPaths(root).
			WithTarget("wasm").
			WithRegoAnnotationEntrypoints(true)

		if err := compiler.Build(t.Context()); err != nil {
			t.Fatal(err)
		}

		resolvers := compiler.bundle.Manifest.WasmResolvers
		if len(resolvers) != 1 {
			t.Fatalf("expected 1 Wasm resolver, got: %d", len(resolvers))
		}

		exp := "has/weird%2Fpackage/but/it_is"
		if resolvers[0].Entrypoint != exp {
			t.Fatalf("expected entrypoint %q, got %q", exp, resolvers[0].Entrypoint)
		}
	})
}

func TestCompilerWasmTargetAnnotationEntrypointEscapedAndCLI(t *testing.T) {
	files := map[string]string{
		"test.rego": `
package a["b c"]

# METADATA
# entrypoint: true
it_is := true

# METADATA
# entrypoint: true
z := true`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		compiler := New().
			WithFS(fsys).
			WithPaths(root).
			WithTarget("wasm").
			WithEntrypoints("a/b c/it_is").
			WithRegoAnnotationEntrypoints(true)

		if err := compiler.Build(t.Context()); err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, r := range compiler.bundle.Manifest.WasmResolvers {
			got = append(got, r.Entrypoint)
		}

		exp := []string{"a/b c/it_is", "a/b%20c/z"}
		if !slices.Equal(got, exp) {
			t.Fatalf("expected entrypoints %v, got %v", exp, got)
		}
	})
}

func TestCompilerWasmTargetAnnotationEntrypointInvalidEscapedCLI(t *testing.T) {
	files := map[string]string{
		"test.rego": `
package a["b c"]

# METADATA
# entrypoint: true
it_is := true`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		compiler := New().
			WithFS(fsys).
			WithPaths(root).
			WithTarget("wasm").
			WithEntrypoints("a/b%20c/it_is").
			WithRegoAnnotationEntrypoints(true)

		err := compiler.Build(t.Context())
		if err == nil || !strings.Contains(err.Error(), "does not refer to a rule") {
			t.Fatalf("expected unmapped entrypoint error, got: %v", err)
		}
	})
}

// TestCompilerWasmTargetPackageAnnotationEntrypoint tests that a package-level
// entrypoint annotation works correctly for wasm target builds without any
// explicit -e flag. Regression test for https://github.com/open-policy-agent/opa/issues/8854
func TestCompilerWasmTargetPackageAnnotationEntrypoint(t *testing.T) {
	files := map[string]string{
		"complex.rego": `# METADATA
# entrypoint: true
package complex

access if {
	input.user == "u"
}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {
			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithRegoAnnotationEntrypoints(true)

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) != 1 {
				t.Fatalf("expected 1 Wasm module, got: %d", len(compiler.bundle.WasmModules))
			}

			expWasmResolvers := []bundle.WasmResolver{
				{
					Entrypoint: "complex",
					Module:     "/policy.wasm",
				},
			}

			if len(expWasmResolvers) != len(compiler.bundle.Manifest.WasmResolvers) {
				t.Fatalf("\nExpected WasmResolvers:\n  %+v\nGot:\n  %+v\n", expWasmResolvers, compiler.bundle.Manifest.WasmResolvers)
			}

			for i, expWasmResolver := range expWasmResolvers {
				if !expWasmResolver.Equal(&compiler.bundle.Manifest.WasmResolvers[i]) {
					t.Fatalf("WasmResolver at index %v mismatch\n\nExpected WasmResolvers:\n  %+v\nGot:\n  %+v\n",
						i, expWasmResolvers, compiler.bundle.Manifest.WasmResolvers)
				}
			}

			// The package-level annotation must be preserved in the output bundle's
			// source module: pruneBundleEntrypoints should not strip it since the
			// package itself is always retained in the bundle.
			if len(compiler.bundle.Modules) != 1 {
				t.Fatalf("expected 1 module in bundle, got %d", len(compiler.bundle.Modules))
			}
			mod := compiler.bundle.Modules[0].Parsed
			if len(mod.Annotations) != 1 || !mod.Annotations[0].Entrypoint {
				t.Errorf("expected package-level entrypoint annotation to be preserved in bundle module, got annotations: %v", mod.Annotations)
			}
		})
	}
}

func TestCompilerWasmTargetEntrypointDependents(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test
			import rego.v1

			p if { q }
			q if { r }
			r := 1
			s := 2
			z if { r }`}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test/r", "test/z").
				WithCapabilities(wasmABIVersions(ast.WasmABIVersion{Version: 1}))
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) != 1 {
				t.Fatalf("expected 1 Wasm modules, got: %d", len(compiler.bundle.WasmModules))
			}

			expManifest := bundle.Manifest{}
			expManifest.Init()
			expManifest.SetRegoVersion(ast.DefaultRegoVersion)
			expManifest.WasmResolvers = []bundle.WasmResolver{
				{
					Entrypoint: "test/r",
					Module:     "/policy.wasm",
				},
				{
					Entrypoint: "test/z",
					Module:     "/policy.wasm",
				},
				{
					Entrypoint: "test/p",
					Module:     "/policy.wasm",
				},
				{
					Entrypoint: "test/q",
					Module:     "/policy.wasm",
				},
			}

			if !compiler.bundle.Manifest.Equal(expManifest) {
				t.Fatalf("\nExpected manifest: %+v\nGot: %+v\n", expManifest, compiler.bundle.Manifest)
			}

			ensureEntrypointRemoved(t, compiler.bundle, "test/p")
			ensureEntrypointRemoved(t, compiler.bundle, "test/q")
			ensureEntrypointRemoved(t, compiler.bundle, "test/r")
		})
	}
}

func TestCompilerWasmTargetLazyCompile(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test
		import rego.v1

		p if { input.x = q }
		q := "foo"`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("wasm").
				WithEntrypoints("test/p").
				WithOptimizationLevel(1).
				WithCapabilities(wasmABIVersions(ast.WasmABIVersion{Version: 1}))
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.WasmModules) == 0 {
				t.Fatal("expected to find compiled wasm module")
			}

			if _, exists := compiler.compiler.Modules["optimized/test.rego"]; !exists {
				t.Fatal("expected to find optimized module on compiler")
			}

			ensureEntrypointRemoved(t, compiler.bundle, "test/p")
		})
	}
}

func TestCompilerPlanTargetOptimizationLocations(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test
import rego.v1

r[k] := "first" if { k := input.k }
r[k] := "second" if { k := input.k }
`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		compiler := New().
			WithRegoVersion(ast.RegoV1).
			WithFS(fsys).
			WithPaths(root).
			WithTarget(TargetPlan).
			WithEntrypoints("test/r").
			WithOptimizationLevel(1)
		if err := compiler.Build(t.Context()); err != nil {
			t.Fatal(err)
		}

		var locations []*ir.Location
		var walkBlock func(*ir.Block)
		walkBlock = func(block *ir.Block) {
			for _, stmt := range block.Stmts {
				switch stmt := stmt.(type) {
				case *ir.ObjectInsertOnceStmt:
					locations = append(locations, stmt.GetLocation())
				case *ir.BlockStmt:
					for _, nested := range stmt.Blocks {
						walkBlock(nested)
					}
				case *ir.ScanStmt:
					walkBlock(stmt.Block)
				case *ir.NotStmt:
					walkBlock(stmt.Block)
				case *ir.WithStmt:
					walkBlock(stmt.Block)
				}
			}
		}

		for _, plan := range compiler.policy.Plans.Plans {
			for _, block := range plan.Blocks {
				walkBlock(block)
			}
		}
		for _, fn := range compiler.policy.Funcs.Funcs {
			for _, block := range fn.Blocks {
				walkBlock(block)
			}
		}

		if len(locations) != 2 {
			t.Fatalf("expected two ObjectInsertOnceStmt locations, got %d", len(locations))
		}
		for i, wantRow := range []int{4, 5} {
			loc := locations[i]
			if loc == nil {
				t.Fatalf("ObjectInsertOnceStmt %d has no location", i)
			}
			if loc.Row != wantRow {
				t.Errorf("ObjectInsertOnceStmt %d: expected row %d, got %d", i, wantRow, loc.Row)
			}
			if got := compiler.policy.Static.Files[loc.File].Value; got != "test.rego" {
				t.Errorf("ObjectInsertOnceStmt %d: expected file test.rego, got %q", i, got)
			}
		}
	})
}

func TestCompilerWasmTargetOptimizeDynamicBuiltin(t *testing.T) {
	files := map[string]string{
		"policy.rego": `package authz
		import rego.v1

		default allow := false

		allow if {
			"Group:1001" in graph.reachable(data.membership, {input.user})
			"ResourceGroup:1001" in graph.reachable(data.membership, {input.resource})
		}`,
	}

	for _, level := range []int{1, 2} {
		t.Run(fmt.Sprintf("optimization_level_%d", level), func(t *testing.T) {
			test.WithTestFS(files, true, func(root string, fsys fs.FS) {
				compiler := New().
					WithRegoVersion(ast.RegoV1).
					WithFS(fsys).
					WithPaths(root).
					WithTarget(TargetWasm).
					WithEntrypoints("authz/allow").
					WithOptimizationLevel(level).
					WithCapabilities(wasmABIVersions(ast.WasmABIVersion{Version: 1}))
				if err := compiler.Build(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(compiler.policy.Static.Files) == 0 {
					t.Fatal("expected source file locations in compiled policy")
				}
				if len(compiler.bundle.WasmModules) != 1 {
					t.Fatalf("expected 1 Wasm module, got %d", len(compiler.bundle.WasmModules))
				}
			})
		})
	}
}

func ensureEntrypointRemoved(t *testing.T, b *bundle.Bundle, e string) {
	t.Helper()
	r, err := ref.ParseDataPath(e)
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}
	for _, mf := range b.Modules {
		for _, rule := range mf.Parsed.Rules {
			if rule.Path().Equal(r) {
				t.Errorf("expected entrypoint to be removed from rego all modules in bundle, found rule: %s in %s", rule.Path(), mf.Path)
			}
		}
	}
}

func TestCompilerPlanTarget(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = 7
		q = p+1`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("test/p", "test/q")
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.PlanModules) == 0 {
				t.Fatal("expected to find compiled plan module")
			}
		})
	}
}

// TestCompilerPlanTargetDeterministicModuleOrder is a regression test that
// checks that the plan target's output does not depend on randomized Go
// map iteration order.
//
// To exercise this, we build the plan target with a fixed set of modules,
// each providing rules in the same package, and compile the target several
// times in a row. Because the planner is sensitive to module ordering in its
// inputs, any differences in the output plan files indicates that the
// compiler is providing the modules in a non-deterministic order, such as
// when using the c.compiler.Modules map directly.
func TestCompilerPlanTargetDeterministicModuleOrder(t *testing.T) {
	const numModules = 40

	files := map[string]string{}
	for i := range numModules {
		files[fmt.Sprintf("mod%03d.rego", i)] = fmt.Sprintf(
			"package authz\nimport rego.v1\nallow if input.x == %d\n", i)
	}

	planBytes := func() []byte {
		t.Helper()
		var out []byte
		// Use the in-memory FS so module file paths are stable across builds.
		test.WithTestFS(files, true, func(root string, fsys fs.FS) {
			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("authz/allow")
			if err := compiler.Build(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(compiler.bundle.PlanModules) == 0 {
				t.Fatal("expected to find compiled plan module")
			}
			out = slices.Clone(compiler.bundle.PlanModules[0].Raw)
		})
		return out
	}

	want := planBytes()
	// Build several more times. Go randomizes map iteration order for each map
	// instance, so unstable module ordering should surface here.
	for i := range 16 {
		if got := planBytes(); !bytes.Equal(want, got) {
			t.Fatalf("plan bytes differ across builds on iteration %d:\nwant=%s\n\ngot=%s", i, want, got)
		}
	}
}

func TestCompilerPlanTargetPruneUnused(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test
		import rego.v1
		p contains 1
		f(x) if { p[x] }`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("test").
				WithPruneUnused(true)
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(compiler.bundle.PlanModules) == 0 {
				t.Fatal("expected to find compiled plan module")
			}

			plan := compiler.bundle.PlanModules[0].Raw
			var policy ir.Policy

			if err := json.Unmarshal(plan, &policy); err != nil {
				t.Fatal(err)
			}
			if exp, act := 1, len(policy.Funcs.Funcs); act != exp {
				t.Fatalf("expected %d funcs, got %d", exp, act)
			}
			f := policy.Funcs.Funcs[0]
			if exp, act := "g0.data.test.p", f.Name; act != exp {
				t.Fatalf("expected func named %v, got %v", exp, act)
			}
		})
	}
}

func TestCompilerPlanTargetUnmatchedEntrypoints(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p := 7
		q := p + 1`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("test/p", "test/q", "test/no")
			err := compiler.Build(t.Context())
			if err == nil {
				t.Error("expected error from unmatched entrypoint")
			}
			expectError := "entrypoint \"test/no\" does not refer to a rule or policy decision"
			if err.Error() != expectError {
				t.Errorf("expected error %s, got: %s", expectError, err.Error())
			}
		})
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithTarget("plan").
				WithEntrypoints("foo", "foo.bar", "test/no")
			err := compiler.Build(t.Context())
			if err == nil {
				t.Error("expected error from unmatched entrypoints")
			}
			expectError := "entrypoint \"foo\" does not refer to a rule or policy decision"
			if err.Error() != expectError {
				t.Errorf("expected error %s, got: %s", expectError, err.Error())
			}
		})
	}
}

func TestCompilerRegoEntrypointAnnotations(t *testing.T) {
	tests := []struct {
		note            string
		entrypoints     []string
		modules         map[string]string
		data            string
		roots           []string
		wantEntrypoints map[string]struct{}
	}{
		{
			note:        "implied document scope annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1

# METADATA
# entrypoint: true
p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/p": {},
			},
		},
		{
			note:        "package annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
# METADATA
# entrypoint: true
package test

import rego.v1

p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test": {},
			},
		},
		{
			note:        "nested rule annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1
import data.test.nested

p if {
	q[input.x]
	nested.p
}

q contains 1
q contains 2
q contains 3
				`,
				"test/nested.rego": `
package test.nested

import rego.v1

# METADATA
# entrypoint: true
p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/nested/p": {},
			},
		},
		{
			note:        "nested package annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1
import data.test.nested

p if {
	q[input.x]
	nested.p
}

q contains 1
q contains 2
q contains 3
				`,
				"test/nested.rego": `
# METADATA
# entrypoint: true
package test.nested

import rego.v1

p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/nested": {},
			},
		},
		{
			note:        "mixed manual entrypoints + annotation entrypoints",
			entrypoints: []string{"test/p"},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1
import data.test.nested

p if {
	q[input.x]
	nested.p
}

q contains 1
q contains 2
q contains 3
				`,
				"test/nested.rego": `
# METADATA
# entrypoint: true
package test.nested

import rego.v1

p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/nested": {},
				"test/p":      {},
			},
		},
		{
			note:        "overlapping manual entrypoints + annotation entrypoints",
			entrypoints: []string{"test/p"},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1

# METADATA
# entrypoint: true
p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/p": {},
			},
		},
		{
			note:        "ref head rule annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1

# METADATA
# entrypoint: true
a.b.c.p if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/a/b/c/p": {},
			},
		},
		{
			note:        "mixed ref head rule/package annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
# METADATA
# entrypoint: true
package test.a.b.c

import rego.v1

# METADATA
# entrypoint: true
d.e.f.g if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/a/b/c":         {},
				"test/a/b/c/d/e/f/g": {},
			},
		},
		{
			note:        "numbers in refs annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1

# METADATA
# entrypoint: true
a.b[1.0] if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/a/b/1.0": {},
			},
		},
		{
			note:        "string path with brackets annotation",
			entrypoints: []string{},
			modules: map[string]string{
				"test.rego": `
package test

import rego.v1

# METADATA
# entrypoint: true
a.b["1.0.0"].foo if {
	q[input.x]
}

q contains 1
q contains 2
q contains 3
				`,
			},
			wantEntrypoints: map[string]struct{}{
				"test/a/b/1.0.0/foo": {},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			for _, useMemoryFS := range []bool{false, true} {
				test.WithTestFS(tc.modules, useMemoryFS, func(root string, fsys fs.FS) {
					compiler := New().
						WithFS(fsys).
						WithPaths(root).
						WithTarget("plan").
						WithEntrypoints(tc.entrypoints...).
						WithRegoAnnotationEntrypoints(true).
						WithPruneUnused(true)
					err := compiler.Build(t.Context())
					if err != nil {
						t.Fatal(err)
					}

					// Ensure we have the right number of entrypoints.
					if len(compiler.entrypoints) != len(tc.wantEntrypoints) {
						t.Fatalf("Wrong number of entrypoints. Expected %v, got %v.", tc.wantEntrypoints, compiler.entrypoints)
					}

					// Ensure those entrypoints match the ones we expect.
					for _, entrypoint := range compiler.entrypoints {
						if _, found := tc.wantEntrypoints[entrypoint]; !found {
							t.Fatalf("Unexpected entrypoint '%s'", entrypoint)
						}
					}
				})
			}
		})
	}
}

func TestCompilerSetRevision(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = true`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithRevision("deadbeef")
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if compiler.bundle.Manifest.Revision != "deadbeef" {
				t.Fatal("expected revision to be set but got:", compiler.bundle.Manifest)
			}
		})
	}
}

func TestCompilerSetMetadata(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		p = true`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			metadata := map[string]any{"OPA version": "0.36.1"}
			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithMetadata(&metadata)

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if compiler.bundle.Manifest.Metadata["OPA version"] != "0.36.1" {
				t.Fatal("expected metadata to be set but got:", compiler.bundle.Manifest)
			}
		})
	}
}

func TestCompilerMultipleBundlePlacement(t *testing.T) {
	rv := strconv.Itoa(ast.RegoV1.Int())
	defaultFiles := map[string]string{
		"a/.manifest": `{"roots": ["a"], "rego_version": ` + rv + `, "file_rego_versions": {"/x.rego": 0}}`,
		"a/x.rego":    "package a\n\np = 1\n",
		"b/.manifest": `{"roots": ["b"], "rego_version": ` + rv + `}`,
		"b/y.rego":    "package b\n\nq := 1\n",
	}
	wasmFiles := map[string]string{
		"w/.manifest":   `{"roots": ["w"], "rego_version": ` + rv + `, "wasm": [{"entrypoint": "w/p", "module": "/policy.wasm"}]}`,
		"w/policy.wasm": "not-really-wasm",
		"x/.manifest":   `{"roots": ["x"], "rego_version": ` + rv + `}`,
		"x/y.rego":      "package x\n\nq := 1\n",
	}

	// Prefixes are the paths as typed, so expected names may depend on root.
	abs := func(root string) string { return path.Join("/", filepath.ToSlash(root)) }

	tests := []struct {
		note  string
		files map[string]string
		cwd   string
		paths func(root string) []string
		exp   func(root string) []string
		err   string
	}{
		{
			note:  "absolute paths",
			paths: func(root string) []string { return []string{filepath.Join(root, "a"), filepath.Join(root, "b")} },
			exp: func(root string) []string {
				return []string{"/.manifest", "/data.json", abs(root) + "/a/x.rego", abs(root) + "/b/y.rego"}
			},
		},
		{
			note: "file URLs",
			paths: func(root string) []string {
				return []string{"file://" + filepath.ToSlash(filepath.Join(root, "a")), "file://" + filepath.ToSlash(filepath.Join(root, "b"))}
			},
			exp: func(root string) []string {
				return []string{"/.manifest", "/data.json", abs(root) + "/a/x.rego", abs(root) + "/b/y.rego"}
			},
		},
		{
			note:  "wasm modules and resolvers",
			files: wasmFiles,
			cwd:   ".",
			paths: func(string) []string { return []string{"w", "x"} },
			exp: func(string) []string {
				return []string{"/.manifest", "/data.json", "/w/policy.wasm", "/x/y.rego"}
			},
		},
		{
			note:  "single bundle with wasm",
			files: wasmFiles,
			paths: func(root string) []string { return []string{filepath.Join(root, "w")} },
			exp:   func(string) []string { return []string{"/.manifest", "/data.json", "/policy.wasm"} },
		},
		{
			note:  "duplicate prefix with trailing slash",
			cwd:   ".",
			paths: func(string) []string { return []string{"a", "a/"} },
			err:   "would both be placed under",
		},
		{
			note:  "duplicate prefix with dot",
			cwd:   ".",
			paths: func(string) []string { return []string{"a", "./a/."} },
			err:   "would both be placed under",
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			files := defaultFiles
			if tc.files != nil {
				files = tc.files
			}
			test.WithTempFS(files, func(root string) {
				if tc.cwd != "" {
					t.Chdir(filepath.Join(root, tc.cwd))
				}
				buf := bytes.NewBuffer(nil)
				compiler := New().WithPaths(tc.paths(root)...).WithAsBundle(true).WithOutput(buf)
				err := compiler.Build(t.Context())
				if tc.err != "" {
					if err == nil || !strings.Contains(err.Error(), tc.err) {
						t.Fatalf("expected error containing %q, got %v", tc.err, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}

				exp := tc.exp(root)
				slices.Sort(exp)
				if names := tarEntryNames(t, buf); !slices.Equal(names, exp) {
					t.Fatalf("expected entries %v but got %v", exp, names)
				}

				// RelativePath must match the merged manifest's file_rego_versions keys.
				for _, m := range compiler.bundle.Modules {
					if m.RelativePath != m.URL {
						t.Errorf("expected RelativePath %q to equal URL %q", m.RelativePath, m.URL)
					}
					expV := ast.RegoV1
					if strings.HasSuffix(m.URL, "/a/x.rego") {
						expV = ast.RegoV0
					}
					if got, err := compiler.bundle.RegoVersionForFile(m.RelativePath, ast.RegoUndefined); err != nil || got != expV {
						t.Errorf("%s: expected rego version %v, got %v (err: %v)", m.URL, expV, got, err)
					}
				}
				for _, m := range compiler.bundle.WasmModules {
					if m.URL != m.Path {
						t.Errorf("expected wasm URL %q to equal Path %q", m.URL, m.Path)
					}
				}
				if tc.note == "wasm modules and resolvers" {
					rs := compiler.bundle.Manifest.WasmResolvers
					if len(rs) != 1 || rs[0].Module != "/w/policy.wasm" {
						t.Fatalf("unexpected wasm resolvers: %+v", rs)
					}
				}
			})
		})
	}
}

func TestCompilerTargetReplacesInheritedArtifacts(t *testing.T) {
	rv := strconv.Itoa(ast.DefaultRegoVersion.Int())
	files := map[string]string{
		"w/.manifest": `{"roots": ["w"], "rego_version": ` + rv + `}`,
		"w/w.rego":    "package w\n\np := 1\n",
		"x/.manifest": `{"roots": ["x"], "rego_version": ` + rv + `}`,
		"x/x.rego":    "package x\n\nq := 1\n",
	}
	caps := wasmABIVersions(ast.WasmABIVersion{Version: 1})

	tests := []struct {
		note   string
		target string
		paths  []string
		entry  string
		check  func(t *testing.T, out *bytes.Buffer)
	}{
		{
			note:   "plan",
			target: TargetPlan,
			paths:  []string{"in.tar.gz"},
			entry:  "w/p",
			check: func(t *testing.T, out *bytes.Buffer) {
				var plans []string
				for _, n := range tarEntryNames(t, out) {
					if strings.HasSuffix(n, "plan.json") {
						plans = append(plans, n)
					}
				}
				if !slices.Equal(plans, []string{"/plan.json"}) {
					t.Fatalf("expected exactly one plan entry, got %v", plans)
				}
			},
		},
		{
			note:   "wasm",
			target: TargetWasm,
			paths:  []string{"in.tar.gz", "x"},
			entry:  "x/q",
			check: func(t *testing.T, out *bytes.Buffer) {
				b, err := bundle.NewReader(out).Read()
				if err != nil {
					t.Fatal(err)
				}
				if len(b.Manifest.WasmResolvers) != 1 || b.Manifest.WasmResolvers[0].Entrypoint != "x/q" {
					t.Fatalf("expected only the x/q resolver, got %+v", b.Manifest.WasmResolvers)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			test.WithTempFS(files, func(root string) {
				t.Chdir(root)

				first := bytes.NewBuffer(nil)
				err := New().WithPaths("w").WithTarget(tc.target).WithEntrypoints("w/p").
					WithRoots("w").WithCapabilities(caps).WithOutput(first).Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile("in.tar.gz", first.Bytes(), 0o600); err != nil {
					t.Fatal(err)
				}

				second := bytes.NewBuffer(nil)
				err = New().WithPaths(tc.paths...).WithAsBundle(true).WithTarget(tc.target).
					WithEntrypoints(tc.entry).WithCapabilities(caps).WithOutput(second).Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				tc.check(t, second)
			})
		})
	}
}

func TestCompilerDuplicateModuleURLIsNormalized(t *testing.T) {
	mod := ast.MustParseModule("package a\n\np := 1\n")
	b := &bundle.Bundle{Modules: []bundle.ModuleFile{
		{URL: "a.rego", Parsed: mod},
		{URL: "/a.rego", Parsed: mod},
	}}
	if _, err := compile(ast.CapabilitiesForThisVersion(), b, debug.Discard(), false, ast.EvalModeTopdown); err == nil || !strings.Contains(err.Error(), "duplicate module URL") {
		t.Fatalf("expected duplicate module URL error, got %v", err)
	}
}

func TestCompileIRBuildsNoIndices(t *testing.T) {
	mod := ast.MustParseModule("package a\n\np if input.x == 1\np if input.x == 2\n")
	b := &bundle.Bundle{Modules: []bundle.ModuleFile{{URL: "a.rego", Parsed: mod}}}
	for _, mode := range []ast.CompilerEvalMode{ast.EvalModeTopdown, ast.EvalModeIR} {
		c, err := compile(ast.CapabilitiesForThisVersion(), b, debug.Discard(), false, mode)
		if err != nil {
			t.Fatal(err)
		}
		if indexed := c.RuleIndex(ast.MustParseRef("data.a.p")) != nil; indexed != (mode == ast.EvalModeTopdown) {
			t.Errorf("eval mode %v: expected a rule index: %v", mode, mode == ast.EvalModeTopdown)
		}
	}
}

func TestCompilerOptimizationSupportModuleNameCollision(t *testing.T) {
	files := map[string]string{
		".manifest": `{"roots": ["test", "foo"]}`,
		"optimized/test.rego": `package test

p if { input.x == data.foo }

keep := 3
`,
		"data.json": `{"foo": 1}`,
	}

	test.WithTempFS(files, func(root string) {
		buf := bytes.NewBuffer(nil)
		err := New().WithRegoVersion(ast.RegoV1).WithPaths(root).WithAsBundle(true).
			WithOptimizationLevel(1).WithEntrypoints("test/p").WithOutput(buf).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		names := tarEntryNames(t, bytes.NewReader(buf.Bytes()))
		for i := 1; i < len(names); i++ {
			if names[i] == names[i-1] {
				t.Fatalf("duplicate tar entry %q in %v", names[i], names)
			}
		}

		b, err := bundle.NewReader(bytes.NewReader(buf.Bytes())).WithRegoVersion(ast.RegoV1).Read()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(b.Modules, func(m bundle.ModuleFile) bool {
			return slices.ContainsFunc(m.Parsed.Rules, func(r *ast.Rule) bool { return r.Head.Name == "keep" })
		}) {
			t.Fatalf("expected rule keep to survive, got modules %v", names)
		}
	})
}

func tarEntryNames(t *testing.T, r io.Reader) []string {
	t.Helper()
	gr, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gr)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	slices.Sort(names)
	return names
}

func TestCompilerSetRoots(t *testing.T) {
	files := map[string]string{
		"test.rego": `package test

		import data.common

		x = true`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			compiler := New().
				WithFS(fsys).
				WithPaths(root).
				WithRoots("test")

			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(*compiler.bundle.Manifest.Roots) != 1 || (*compiler.bundle.Manifest.Roots)[0] != "test" {
				t.Fatal("expected roots to be set to ['test'] but got:", compiler.bundle.Manifest.Roots)
			}
		})
	}
}

func TestCompilerOutput(t *testing.T) {
	// NOTE(tsandall): must use format package here because the compiler formats.
	mod := ast.MustParseModuleWithOpts(`package test
		p { input.x = data.foo }`, ast.ParserOptions{RegoVersion: ast.RegoV0})
	files := map[string]string{
		"test.rego": string(format.MustAstWithOpts(mod, format.Opts{RegoVersion: ast.RegoV0})),
		"data.json": `{"foo": 1}`,
		".manifest": `{"rego_version": 0}`,
	}

	for _, useMemoryFS := range []bool{false, true} {
		test.WithTestFS(files, useMemoryFS, func(root string, fsys fs.FS) {

			buf := bytes.NewBuffer(nil)
			compiler := New().
				WithAsBundle(true). // To respect the manifest file.
				WithFS(fsys).
				WithPaths(root).
				WithOutput(buf)
			err := compiler.Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			// Check that the written bundle is expected.
			result, err := bundle.NewReader(buf).Read()
			if err != nil {
				t.Fatal(err)
			}

			exp, err := loader.NewFileLoader().WithFS(fsys).AsBundle(root)
			if err != nil {
				t.Fatal(err)
			}

			// Output URLs are relative to the bundle root.
			for i := range exp.Modules {
				exp.Modules[i].URL = exp.Modules[i].RelativePath
			}
			expWritten := *exp
			expWritten.Modules = slices.Clone(exp.Modules)
			for i := range expWritten.Modules {
				expWritten.Modules[i].Path = expWritten.Modules[i].RelativePath
			}

			if !expWritten.Equal(result) {
				t.Fatalf("expected-1:\n\n%+v\n\ngot-1:\n\n%+v", *exp, result)
			}

			if !exp.Manifest.Equal(result.Manifest) {
				t.Fatalf("expected-2:\n\n%+v\n\ngot-2:\n\n%+v", exp.Manifest, result.Manifest)
			}

			// Check that the returned bundle is the expected.
			compiled := compiler.Bundle()

			if !exp.Equal(*compiled) {
				t.Fatalf("expected-3:\n\n%v\n\ngot-3:\n\n%v", *exp, *compiled)
			}

			if !exp.Manifest.Equal(compiled.Manifest) {
				t.Fatalf("expected-4:\n\n%v\n\ngot-4:\n\n%v", exp.Manifest, compiled.Manifest)
			}
		})
	}
}

func TestOptimizerNoops(t *testing.T) {
	tests := []struct {
		note        string
		entrypoints []string
		modules     map[string]string
	}{
		{
			note:        "recursive result",
			entrypoints: []string{"data.test.foo"},
			modules: map[string]string{
				"test.rego": `
					package test.foo.bar

					p if { input.x = 1 }
				`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			o := getOptimizer(tc.modules, "", tc.entrypoints, nil, "", ast.ParserOptions{AllFutureKeywords: true})
			cpy := o.bundle.Copy()
			err := o.Do(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !o.bundle.Equal(cpy) {
				t.Fatalf("Expected no change:\n\n%v\n\nGot:\n\n%v", prettyBundle{cpy}, prettyBundle{*o.bundle})
			}
		})
	}
}

func TestOptimizerErrors(t *testing.T) {
	tests := []struct {
		note        string
		entrypoints []string
		modules     map[string]string
		wantErr     error
	}{
		{
			note:        "undefined entrypoint",
			entrypoints: []string{"data.test.p"},
			wantErr:     errors.New("undefined entrypoint data.test.p"),
		},
		{
			note:        "compile error",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test
					p if { data.test.p }
				`,
			},
			wantErr: errors.New("1 error occurred: test.rego:3: rego_recursion_error: rule data.test.p is recursive: data.test.p -> data.test.p"),
		},
		{
			note:        "partial eval error",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test
					p if { {k: v | k = ["a", "a"][_]; v = [0, 1][_] } }
				`,
			},
			wantErr: errors.New("test.rego:3: eval_conflict_error: object keys must be unique"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			o := getOptimizer(tc.modules, "", tc.entrypoints, nil, "", ast.ParserOptions{AllFutureKeywords: true})
			cpy := o.bundle.Copy()
			got := o.Do(t.Context())
			if got == nil || got.Error() != tc.wantErr.Error() {
				t.Fatalf("expected error to be %v but got %v", tc.wantErr, got)
			}
			if !o.bundle.Equal(cpy) {
				t.Fatalf("Expected no change:\n\n%v\n\nGot:\n\n%v", prettyBundle{cpy}, prettyBundle{*o.bundle})
			}
		})
	}
}

func TestOptimizerOutput(t *testing.T) {
	tests := []struct {
		note          string
		entrypoints   []string
		modules       map[string]string
		data          string
		roots         []string
		namespace     string
		wantModules   map[string]string
		reparse       bool // compare the modules as printed: wildcards generated by the optimizer have other names than parsed ones
		parserOptions ast.ParserOptions
	}{
		{
			note:        "rule pruning",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if {
						q[input.x]
					}

					q contains 1
					q contains 2
					q contains 3
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p = __result__ if { 1 = input.x; __result__ = true }
					p = __result__ if { 2 = input.x; __result__ = true }
					p = __result__ if { 3 = input.x; __result__ = true }
				`,
				"test.rego": `
					package test

					q contains 1
					q contains 2
					q contains 3
				`,
			},
		},
		{
			note:        "support rules",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					default p = false

					p if { q[input.x] }

					q contains 1
					q contains 2`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default p = false

					p = true if { 1 = input.x }
					p = true if { 2 = input.x }

				`,
				"test.rego": `
					package test

					q contains 1
					q contains 2
				`,
			},
		},
		{
			note:        "support rules, ref heads",
			entrypoints: []string{"data.test.p.q.r"},
			modules: map[string]string{
				"test.rego": `
					package test

					default p.q.r = false
					p.q.r if { q[input.x] }

					q contains 1
					q contains 2`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default p.q.r = false
					p.q.r = true if { 1 = input.x }
					p.q.r = true if { 2 = input.x }

				`,
				"test.rego": `
					package test

					q contains 1
					q contains 2
				`,
			},
		},
		{
			note:        "multiple entrypoints",
			entrypoints: []string{"data.test.p", "data.test.r", "data.test.s"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if {
						q[input.x]
					}

					r if {
						q[input.x]
					}

					s if {
						q[input.x]
					}

					q contains 1
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p = __result__ if { 1 = input.x; __result__ = true }
				`,
				"optimized/test.1.rego": `
					package test

					r = __result__ if { 1 = input.x; __result__ = true }
				`,
				"optimized/test.2.rego": `
					package test

					s = __result__ if { 1 = input.x; __result__ = true }
				`,
				"test.rego": `
					package test

					q contains 1 if { true }
				`,
			},
		},
		{
			note:        "package pruning",
			entrypoints: []string{"data.test.foo"},
			modules: map[string]string{
				"test.rego": `
					package test.foo.bar

					p = true
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					foo = __result__ if { __result__ = {"bar": {"p": true}} }`,
			},
		},
		{
			note:        "entrypoint dependent integrity",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if { q[input.x] }

					q contains x if {
						s[x]
					}

					s contains 1
					s contains 2

					t if {
						p
					}

					r if { t with q as {3} }
				`,
			},
			wantModules: map[string]string{
				"optimized/test.1.rego": `
					package test

					p = __result__ if { data.test.q[input.x]; __result__ = true }
				`,
				"optimized/test.rego": `
					package test

					q contains 1 if { true }
					q contains 2 if { true }
				`,
				"test.rego": `
					package test

					s contains 1 if { true }
					s contains 2 if { true }
					t if { p }
					r = true if { t with q as {3} }
				`,
			},
		},
		{
			note:        "output filename safety",
			entrypoints: []string{`data.test["foo bar"].p`},
			modules: map[string]string{
				"x.rego": `
					package test["foo bar"]  # package does not match safe pattern so use alt. format
					p if { q[input.x] }
					q contains 1
					q contains 2
				`,
			},
			wantModules: map[string]string{
				"optimized/partial/0/0.rego": `
					package test["foo bar"]
					p = __result__ if { 1 = input.x; __result__ = true }
					p = __result__ if { 2 = input.x; __result__ = true }
				`,
				"x.rego": `
					package test["foo bar"]

					q contains 1
					q contains 2
				`,
			},
		},
		{
			note:        "generated package namespace",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if { not q }
					q if { k[input.a]; k[input.b] }  # generate a product that is not inlined
					k = {1,2,3}
				`,
			},
			wantModules: map[string]string{
				"optimized/partial.rego": `
					package partial

					__not1_0_2__ = true if { 1 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 1 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 1 = input.a; 3 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 3 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 3 = input.b }
				`,
				"optimized/test.rego": `
					package test

					p = __result__ if { not data.partial.__not1_0_2__; __result__ = true }
				`,
				"test.rego": `
					package test

					q = true if { k[input.a]; k[input.b] }
					k = {1, 2, 3} if { true }
				`,
			},
		},
		{
			note:        "configured package namespace",
			entrypoints: []string{"data.test.p"},
			namespace:   "custom",
			modules: map[string]string{
				"test.rego": `
					package test

					p if { not q }
					q if { k[input.a]; k[input.b] }  # generate a product that is not inlined
					k = {1,2,3}
				`,
			},
			wantModules: map[string]string{
				"optimized/custom.rego": `
					package custom

					__not1_0_2__ = true if { 1 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 1 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 1 = input.a; 3 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 2 = input.a; 3 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 1 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 2 = input.b }
					__not1_0_2__ = true if { 3 = input.a; 3 = input.b }
				`,
				"optimized/test.rego": `
					package test

					p = __result__ if { not data.custom.__not1_0_2__; __result__ = true }
				`,
				"test.rego": `
					package test

					q = true if { k[input.a]; k[input.b] }
					k = {1, 2, 3} if { true }
				`,
			},
		},
		{
			note:        "infer unknowns from roots",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if {
						q[x]
						data.external.users[x] == input.user
					}

					q contains "foo"
					q contains "bar"
				`,
			},
			roots: []string{"test"},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p = __result__ if { data.external.users.bar = input.user; __result__ = true }
					p = __result__ if { data.external.users.foo = input.user; __result__ = true }
				`,
				"test.rego": `
					package test

					q contains "foo"
					q contains "bar"
				`,
			},
		},
		{
			note:        "generate rules with type violations: complete doc",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if {
						x := split(input.a, ":")
						f(x[0])
					}

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
			roots: []string{"test"},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p = __result__ if { split(input.a, ":", __local3__1); startswith(__local3__1[0], "foo"); __result__ = true }
				`,
				"test.rego": `
					package test

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
		},
		{
			note:        "generate rules with type violations: partial set",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p contains msg if {
						x := split(input.a, ":")
						f(x[0])
						msg := "test string"
					}

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
			roots: []string{"test"},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p contains "test string" if { split(input.a, ":", __local4__1); startswith(__local4__1[0], "foo") }
				`,
				"test.rego": `
					package test

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
		},
		{
			note:        "generate rules with type violations: partial object",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p[k] = value if {
						x := split(input.a, ":")
						f(x[0])
						k := "a"
						value := 1
					}

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
			roots: []string{"test"},
			wantModules: map[string]string{
				"optimized/test/p.rego": `
					package test.p

					a = 1 if { split(input.a, ":", __local5__1); startswith(__local5__1[0], "foo") }
				`,
				"test.rego": `
					package test

					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
		},
		{
			note:        "generate rules with type violations: negation",
			entrypoints: []string{"data.test.p"},
			modules: map[string]string{
				"test.rego": `
					package test

					p if { not q }
					q if {
						x := split(input.a, ":")
						f(x[0])
					}
					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
			},
			roots: []string{"test"},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					p = __result__ if { not data.partial.__not1_0_2__; __result__ = true }
				`,
				"test.rego": `
					package test
					q = true if { assign(x, split(input.a, ":")); f(x[0]) }
					f(x) if { x == null }
					f(x) if { startswith(x, "foo") }
				`,
				"optimized/partial.rego": `
					package partial
            		__not1_0_2__ = true if { split(input.a, ":", __local3__3); startswith(__local3__3[0], "foo") }
				`,
			},
		},
		{
			note:        "negation: assigned value only used under negation keeps its definedness check",
			reparse:     true,
			entrypoints: []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if {
						role := input.user.role
						not role == "banned"
					}
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not input.user.role = "banned"; _ = input.user.role }
				`,
			},
		},
		{
			note:          "v2 negation: assigned value only used under negation keeps its definedness check",
			reparse:       true,
			parserOptions: ast.ParserOptions{FutureKeywords: []string{"not"}},
			entrypoints:   []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if {
						role := input.user.role
						not role == "banned"
					}
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not input.user.role = "banned"; _ = input.user.role }
				`,
			},
		},
		{
			note:        "negation: function argument inlined into negation keeps its definedness check",
			reparse:     true,
			entrypoints: []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if not denied(input.user)

					denied(user) if user == "alice"
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not input.user = "alice"; _ = input.user }
				`,
				"test.rego": `
					package test

					denied(user) if user == "alice"
				`,
			},
		},
		{
			note:          "v2 negation: function argument is evaluated inside the negation, no definedness check",
			reparse:       true,
			parserOptions: ast.ParserOptions{FutureKeywords: []string{"not"}},
			entrypoints:   []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if not denied(input.user)

					denied(user) if user == "alice"
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not "alice" = input.user }
				`,
				"test.rego": `
					package test

					denied(user) if user == "alice"
				`,
			},
		},
		{
			note:        "negation: negation of an unknown ref gets no definedness check",
			entrypoints: []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if not input.x == 1
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not input.x = 1 }
				`,
			},
		},
		{
			note:          "v2 negation: negation of an unknown ref gets no definedness check",
			parserOptions: ast.ParserOptions{FutureKeywords: []string{"not"}},
			entrypoints:   []string{"data.test.allow"},
			modules: map[string]string{
				"test.rego": `
					package test

					default allow := false

					allow if not input.x == 1
				`,
			},
			wantModules: map[string]string{
				"optimized/test.rego": `
					package test

					default allow = false

					allow = true if { not input.x = 1 }
				`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {

			popts := tc.parserOptions
			o := getOptimizer(tc.modules, tc.data, tc.entrypoints, tc.roots, tc.namespace, popts)
			original := o.bundle.Copy()
			err := o.Do(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if tc.reparse {
				for i := range o.bundle.Modules {
					o.bundle.Modules[i].Parsed = ast.MustParseModuleWithOpts(o.bundle.Modules[i].Parsed.String(), popts)
				}
			}

			exp := &bundle.Bundle{
				Modules: getModuleFiles(tc.wantModules, false, popts),
				Data:    original.Data, // data is not pruned at all today
			}

			if len(tc.roots) > 0 {
				exp.Manifest.Roots = &tc.roots

				// optimizer will add the manifest root in the optimized bundle automatically
				if tc.namespace != "" {
					exp.Manifest.AddRoot(tc.namespace)
				} else {
					exp.Manifest.AddRoot("partial")
				}
			}

			exp.Manifest.Revision = "" // optimizations must reset the revision.

			if !exp.Equal(*o.bundle) {
				t.Errorf("Expected:\n\n%v\n\nGot:\n\n%v", prettyBundle{*exp}, prettyBundle{*o.bundle})
			}

			if !o.bundle.Manifest.Equal(exp.Manifest) {
				t.Errorf("Expected manifest: %v\n\nGot manifest: %v", exp.Manifest, o.bundle.Manifest)
			}
		})
	}
}

// TestOptimizerNegationEquivalence verifies that bundles optimized with shallow
// inlining (-O 1) and with full inlining (-O 2) decide like the policy they were
// built from, also when a value used by a negation is missing or false.
func TestOptimizerNegationEquivalence(t *testing.T) {
	inputs := []string{
		`{}`,
		`{"user": {"role": "banned"}}`,
		`{"user": {"role": "admin"}}`,
		`{"user": "alice"}`,
		`{"user": "bob"}`,
		`{"user": false}`,
		`{"x": "a"}`,
		`{"x": "b"}`,
		`{"x": false}`,
		`{"x": "a", "y": "a"}`,
		`{"x": "a", "y": "b"}`,
	}

	const v2Not = "import future.keywords.not\n"

	tests := []struct {
		note   string
		module string
	}{
		// Affected: a value is bound before, or hoisted into, a negation.
		{
			note: "assigned value, then negation",
			module: `default allow := false
				allow if {
					role := input.user.role
					not role == "banned"
				}`,
		},
		{
			note: "assigned value, then v2 negation",
			module: v2Not + `default allow := false
				allow if {
					role := input.user.role
					not role == "banned"
				}`,
		},
		{
			note: "unified value, then negation",
			module: `default allow := false
				allow if {
					input.x = x
					not x == "a"
				}`,
		},
		{
			note: "explicit presence check, then negation",
			module: `default allow := false
				allow if {
					input.x = _
					not input.x == "a"
				}`,
		},
		{
			note: "call result under negation",
			module: `default allow := false
				allow if {
					x := input.x
					z := lower(x)
					not z == "a"
				}`,
		},
		{
			note: "call result used positively and under negation",
			module: `default allow := false
				allow if {
					x := input.x
					z := lower(x)
					z != "b"
					not z == "a"
				}`,
		},
		{
			note: "function argument inlined into negation",
			module: `default allow := false
				allow if not denied(input.user)
				denied(user) if user == "alice"`,
		},
		{
			note: "argument of a function with a negation",
			module: `default allow := false
				allow if negated(input.x)
				negated(v) if not v == "a"`,
		},
		{
			note: "argument of a function with a negation, v2 negation",
			module: v2Not + `default allow := false
				allow if negated(input.x)
				negated(v) if not v == "a"`,
		},
		{
			note: "argument of a function with an explicit not body",
			module: v2Not + `default allow := false
				allow if negated(input.x)
				negated(v) if not { v == "a" }`,
		},
		{
			note: "two arguments of a function with a negation",
			module: `default allow := false
				allow if negated(input.x, input.y)
				negated(a, b) if not a == b`,
		},
		// Not affected: the negation is intended, or the value is used otherwise.
		{
			note: "negation of an unknown ref",
			module: `default allow := false
				allow if not input.x == "a"`,
		},
		{
			note: "v2 negation of an unknown ref",
			module: v2Not + `default allow := false
				allow if not input.x == "a"`,
		},
		{
			note: "v2 negation of a function argument",
			module: v2Not + `default allow := false
				allow if not denied(input.user)
				denied(user) if user == "alice"`,
		},
		{
			note: "v2 negation of a call",
			module: v2Not + `default allow := false
				allow if not startswith(input.x, "a")`,
		},
		{
			note: "not-body with inner binding",
			module: v2Not + `default allow := false
				allow if not {
					x := input.x
					x == "a"
				}`,
		},
		{
			note: "assigned value also used positively",
			module: `default allow := false
				allow if {
					x := input.x
					x != "b"
					not x == "a"
				}`,
		},
		{
			note: "bare ref presence check",
			module: `default allow := false
				allow if {
					input.x
					not input.x == "a"
				}`,
		},
	}

	ctx := t.Context()
	popts := ast.ParserOptions{}

	eval := func(t *testing.T, opts ...func(*rego.Rego)) map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, in := range inputs {
			rs, err := rego.New(append(opts,
				rego.Query("data.test.allow"),
				rego.Input(util.MustUnmarshalJSON([]byte(in))))...).Eval(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out[in] = "undefined"
			if len(rs) > 0 {
				out[in] = fmt.Sprint(rs[0].Expressions[0].Value)
			}
		}
		return out
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			module := "package test\n" + tc.module
			want := eval(t, rego.Module("test.rego", module))

			for _, shallow := range []bool{true, false} {
				t.Run(fmt.Sprintf("shallow=%v", shallow), func(t *testing.T) {
					o := getOptimizer(map[string]string{"test.rego": module}, "", []string{"data.test.allow"}, nil, "", popts).
						WithShallowInlining(shallow)
					if err := o.Do(ctx); err != nil {
						t.Fatal(err)
					}

					if o.bundle.Data == nil {
						o.bundle.Data = map[string]any{}
					}

					got := eval(t, rego.ParsedBundle("optimized", o.bundle))
					for _, in := range inputs {
						if got[in] != want[in] {
							t.Errorf("input %s: optimized bundle gave %s, policy gives %s\noptimized modules:\n%v",
								in, got[in], want[in], prettyBundle{*o.bundle})
						}
					}
				})
			}
		})
	}
}

func TestCompilerOptimizationMultipleAnnotationEntrypoints(t *testing.T) {
	files := map[string]string{
		"test.rego": `package pkg

# best allow rule ever
# METADATA
# entrypoint: true
allow if {
	is_admin
	has_permission(input.action)
}

# nice deny rule
# METADATA
# entrypoint: true
deny if {
	input.user == "guest"
	input.action == "delete"
}

# METADATA
# description: this rule should keep its MD
other if input.other

is_admin if input.user == "admin"
valid_actions := ["read", "write", "delete"]
has_permission(action) if action in valid_actions
`,
	}

	tests := []struct {
		name            string
		optimizationLvl int
		expectOptimized bool
	}{
		{
			name:            "optimization level 0",
			optimizationLvl: 0,
			expectOptimized: false,
		},
		{
			name:            "optimization level 1",
			optimizationLvl: 1,
			expectOptimized: true,
		},
		{
			name:            "optimization level 2",
			optimizationLvl: 2,
			expectOptimized: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			test.WithTestFS(files, true, func(root string, fsys fs.FS) {
				compiler := New().
					WithFS(fsys).
					WithPaths(root).
					WithOptimizationLevel(tc.optimizationLvl).
					WithRegoAnnotationEntrypoints(true)
				err := compiler.Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}

				// Check what the original "test.rego" remnants look like at different optimization levels
				var originalModule *bundle.ModuleFile
				for i := range compiler.bundle.Modules {
					if compiler.bundle.Modules[i].Path == "test.rego" {
						originalModule = &compiler.bundle.Modules[i]
						break
					}
				}

				if originalModule == nil {
					t.Fatal("expected to find original 'test.rego' in bundle")
				}

				// The behavior differs between optimization levels
				var expectedOriginal string
				switch tc.optimizationLvl {
				case 0: // At level 0, all rules remain unchanged
					expectedOriginal = files["test.rego"]
				case 1: // At level 1, entrypoint rules removed, is_admin and has_permission inlined
					expectedOriginal = `package pkg

# METADATA
# description: this rule should keep its MD
other if input.other

valid_actions := ["read", "write", "delete"]
`
				case 2: // At level 2, entrypoint rules removed, support rules preserved
					expectedOriginal = `package pkg

# METADATA
# description: this rule should keep its MD
other if input.other

is_admin if input.user == "admin"
valid_actions := ["read", "write", "delete"]
has_permission(action) if action in valid_actions
`
				}

				actualOriginal := string(originalModule.Raw)
				if actualOriginal != expectedOriginal {
					t.Errorf("original module mismatch at level %d:\n\nexpected:\n%s\n\ngot:\n%s",
						tc.optimizationLvl, expectedOriginal, actualOriginal)
				}
			})
		})
	}
}

func TestOptimizerError(t *testing.T) {
	tests := []struct {
		note        string
		roots       []string
		entrypoints []string
		modules     map[string]string
		expErr      string
	}{
		{
			// Regression test for https://github.com/open-policy-agent/opa/issues/7321
			note:        "short entrypoint ref",
			roots:       []string{"test"},
			entrypoints: []string{"data.test"},
			modules: map[string]string{
				"test.rego": `
					package test
					p = true`,
			},
			expErr: `invalid entrypoint data.test: to create optimized support module, the entrypoint ref must have at least two components in addition to the 'data' root`,
		},
		{
			// Regression test for https://github.com/open-policy-agent/opa/issues/7321
			note:        "data only entrypoint ref",
			roots:       []string{"test"},
			entrypoints: []string{"data"},
			modules: map[string]string{
				"test.rego": `
					package test
					p = true`,
			},
			expErr: `invalid entrypoint data: to create optimized support module, the entrypoint ref must have at least two components in addition to the 'data' root`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			popts := ast.ParserOptions{AllFutureKeywords: true}
			o := getOptimizer(tc.modules, "", tc.entrypoints, tc.roots, "", popts)

			err := o.Do(t.Context())
			if err == nil {
				t.Fatal("expected error but got nil")
			}
			if err.Error() != tc.expErr {
				t.Fatalf("expected error to be:\n\n%v\n\nbut got:\n\n%v", tc.expErr, err)
			}
		})
	}
}

func TestRefSet(t *testing.T) {
	rs := newRefSet(ast.MustParseRef("input"), ast.MustParseRef("data.foo.bar"))

	expFound := []string{
		"input",
		"input.foo",
		"data.foo.bar",
		"data.foo.bar.baz",
		"data.foo.bar[1]",
	}

	for _, exp := range expFound {
		if !rs.ContainsPrefix(ast.MustParseRef(exp)) {
			t.Fatal("expected to find:", exp)
		}
	}

	expNotFound := []string{
		"x.bar",
		"data",
		"data.bar",
		"data.foo",
	}

	for _, exp := range expNotFound {
		if rs.ContainsPrefix(ast.MustParseRef(exp)) {
			t.Fatal("expected not to find:", exp)
		}
	}

	rs.AddPrefix(ast.MustParseRef("data.foo"))

	if !rs.ContainsPrefix(ast.MustParseRef("data.foo")) {
		t.Fatal("expected to find data.foo after adding to set")
	}

	sorted := rs.Sorted()

	if len(sorted) != 2 || !sorted[0].Equal(ast.MustParseTerm("data.foo")) || !sorted[1].Equal(ast.MustParseTerm("input")) {
		t.Fatal("expected 2 prefixes (data.foo and input) but got:", sorted)
	}

	// The prefixes should not be affected (because data.foo already exists).
	rs.AddPrefix(ast.MustParseRef("data.foo.qux"))
	sorted = rs.Sorted()

	if len(sorted) != 2 || !sorted[0].Equal(ast.MustParseTerm("data.foo")) || !sorted[1].Equal(ast.MustParseTerm("input")) {
		t.Fatal("expected 2 prefixes (data.foo and input) but got:", sorted)
	}

}

func getOptimizer(modules map[string]string, data string, entries []string, roots []string, ns string, popts ast.ParserOptions) *optimizer {

	b := &bundle.Bundle{
		Modules: getModuleFiles(modules, true, popts),
	}

	if data != "" {
		b.Data = util.MustUnmarshalJSON([]byte(data)).(map[string]any)
	}

	if len(roots) > 0 {
		b.Manifest.Roots = &roots
	}

	b.Manifest.Init()
	b.Manifest.Revision = "DEADBEEF" // ensures that the manifest revision is getting reset
	entrypoints := make([]*ast.Term, len(entries))

	for i := range entrypoints {
		entrypoints[i] = ast.MustParseTerm(entries[i])
	}

	o := newOptimizer(ast.CapabilitiesForThisVersion(), b).
		WithEntrypoints(entrypoints)

	if ns != "" {
		o = o.WithPartialNamespace(ns)
	}

	o.resultsymprefix = ""

	return o
}

// https://github.com/open-policy-agent/opa/issues/8369
func TestCompilerOptimizationWithLazyObject(t *testing.T) {
	files := map[string]string{
		"data.json": `{ "foo": { "bar": { } } }`,
	}

	test.WithTestFS(files, true, func(root string, fsys fs.FS) {
		compiler := New().
			WithRegoVersion(ast.RegoV1).
			WithFS(fsys).
			WithPaths(root).
			WithOptimizationLevel(1).
			WithEntrypoints("foo/bar")

		err := compiler.Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
	})
}

func getModuleFiles(src map[string]string, includeRaw bool, popts ast.ParserOptions) []bundle.ModuleFile {

	keys := util.KeysSorted(src)
	modules := make([]bundle.ModuleFile, 0, len(keys))

	for _, k := range keys {
		module, err := ast.ParseModuleWithOpts(k, src[k], popts)
		if err != nil {
			panic(err)
		}
		modules = append(modules, bundle.ModuleFile{
			Parsed: module,
			Path:   k,
			URL:    k,
		})
		if includeRaw {
			modules[len(modules)-1].Raw = []byte(src[k])
		}
	}

	return modules
}

type prettyBundle struct {
	bundle.Bundle
}

func (p prettyBundle) String() string {
	buf := make([]string, 2, 2+len(p.Modules)*5)
	buf[0] = fmt.Sprintf("%d module(s) (hiding data):", len(p.Modules))
	buf[1] = ""

	for _, mf := range p.Modules {
		buf = append(buf,
			"#",
			fmt.Sprintf("# Module: %q", mf.Path),
			"#",
			mf.Parsed.String(),
			"",
		)
	}

	return strings.Join(buf, "\n")
}

func TestCompilerWithBundleVerificationConfig(t *testing.T) {
	keyConfigs := map[string]*bundle.KeyConfig{"foo": {Key: "secret", Algorithm: "HS256"}}

	mod := `package test

p := 7`

	tests := []struct {
		note   string
		signed bool
		vc     *bundle.VerificationConfig
		expErr string
	}{
		{
			note:   "strict config rejects unsigned bundle",
			vc:     bundle.NewVerificationConfig(keyConfigs, "foo", "", nil),
			expErr: "bundle missing .signatures.json file",
		},
		{
			note:   "strict config with no keyid rejects unsigned bundle",
			vc:     bundle.NewVerificationConfig(keyConfigs, "", "", nil),
			expErr: "bundle missing .signatures.json file",
		},
		{
			note:   "strict config accepts signed bundle",
			signed: true,
			vc:     bundle.NewVerificationConfig(keyConfigs, "foo", "", nil),
		},
		{
			note: "optional signature config accepts unsigned bundle",
			vc:   bundle.NewVerificationConfig(keyConfigs, "", "", nil).WithOptionalSignature(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			test.WithTempFS(map[string]string{"bundle.tar.gz": ""}, func(root string) {
				bundleFile := filepath.Join(root, "bundle.tar.gz")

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

				if tc.signed {
					if err := b.GenerateSignature(bundle.NewSigningConfig("secret", "HS256", ""), "foo", true); err != nil {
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

				err = New().
					WithPaths(bundleFile).
					WithAsBundle(true).
					WithBundleVerificationConfig(tc.vc).
					Build(t.Context())

				if tc.expErr == "" {
					if err != nil {
						t.Fatalf("Unexpected error: %v", err)
					}
					return
				}

				if err == nil {
					t.Fatal("expected error, got none")
				}
				if !strings.Contains(err.Error(), tc.expErr) {
					t.Fatalf("expected error to contain:\n\n%s\n\ngot:\n\n%v", tc.expErr, err)
				}
			})
		})
	}
}

func TestPruneAnnotationsAndCommentsWithoutLocations(t *testing.T) {
	mod := ast.MustParseModuleWithOpts("package p\n\n# METADATA\n# title: a\na := 1\n\n# METADATA\n# title: b\nb := 2\n",
		ast.ParserOptions{ProcessAnnotation: true, DropLocations: true})
	annotations, comments := pruneAnnotationsAndComments(mod, func(a *ast.Annotations) bool { return a.Title == "a" })
	if len(annotations) != 1 || annotations[0].Title != "b" {
		t.Errorf("annotations: %v", annotations)
	}
	if len(comments) != len(mod.Comments) {
		t.Errorf("comments: %v", comments)
	}
}

func TestCompilerOptimizationSupportPerEntrypoint(t *testing.T) {
	tests := []struct {
		note        string
		files       map[string]string
		inputs      []string
		rules       []string
		entrypoints [][]string
	}{
		{
			note: "function mocks",
			files: map[string]string{
				"test.rego": `
					package test

					f(x) := x * 2

					p if { q with f as 1 }
					s if { q with f as 100 }
					r if { q }
					q if {
						input.n > 3
						f(input.n) == input.m
					}
				`,
			},
			inputs:      []string{`{"n": 5, "m": 1}`, `{"n": 5, "m": 10}`, `{"n": 5, "m": 100}`},
			rules:       []string{"p", "s", "r"},
			entrypoints: [][]string{{"test/p", "test/s", "test/r"}, {"test/r", "test/s", "test/p"}},
		},
		{
			note: "data mocks",
			files: map[string]string{
				"test.rego": `
					package test

					p if { q with data.max as 100 }
					s if { q with data.max as 1000 }
					r if { q }
					q if input.n < data.max
				`,
				"data.json": `{"max": 10}`,
			},
			inputs:      []string{`{"n": 5}`, `{"n": 50}`, `{"n": 500}`},
			rules:       []string{"p", "s", "r"},
			entrypoints: [][]string{{"test/p", "test/s", "test/r"}},
		},
		{
			note: "negation support rules",
			files: map[string]string{
				"test.rego": `
					package test

					p if { not q }
					s if { not r }

					q if input.x == 1
					q if input.x == 2

					r if input.y == 1
					r if input.y == 2
				`,
			},
			inputs:      []string{`{"x": 1, "y": 5}`, `{"x": 5, "y": 1}`, `{"x": 5, "y": 5}`},
			rules:       []string{"p", "s"},
			entrypoints: [][]string{{"test/p", "test/s"}, {"test/s", "test/p"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			query := func(t *testing.T, opts ...func(*rego.Rego)) map[string]bool {
				t.Helper()
				got := map[string]bool{}
				for _, in := range tc.inputs {
					for _, rule := range tc.rules {
						rs, err := rego.New(append(opts,
							rego.Query("data.test."+rule),
							rego.Input(util.MustUnmarshalJSON([]byte(in))),
						)...).Eval(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						got[in+" "+rule] = rs.Allowed()
					}
				}
				return got
			}

			for _, level := range []int{1, 2} {
				for _, eps := range tc.entrypoints {
					test.WithTempFS(tc.files, func(root string) {
						compiler := New().
							WithRegoVersion(ast.RegoV1).
							WithPaths(root).
							WithOptimizationLevel(level).
							WithEntrypoints(eps...)
						if err := compiler.Build(t.Context()); err != nil {
							t.Fatal(err)
						}

						want := query(t, rego.Load([]string{root}, nil))
						got := query(t, rego.ParsedBundle("optimized", compiler.Bundle()))
						for k, w := range want {
							if got[k] != w {
								t.Errorf("%v (-O=%d, entrypoints %v): optimized %v, unoptimized %v", k, level, eps, got[k], w)
							}
						}
					})
				}
			}
		})
	}
}

// Compiling the rule sets is what checks the policies then.
func TestCompilerBuildCompiledRulesChecks(t *testing.T) {
	files := map[string]string{
		".manifest":  `{"compiled": true}`,
		"authz.rego": "package authz\n\nallow if input.x == 1\n\nbad if count(1)\n",
	}
	test.WithTempFS(files, func(root string) {
		err := New().WithRegoVersion(ast.RegoV1).WithPaths(root).WithAsBundle(true).
			WithOutput(bytes.NewBuffer(nil)).Build(t.Context())
		if err == nil || !strings.Contains(err.Error(), "rego_type_error") {
			t.Fatalf("expected a type error, got %v", err)
		}
	})
}

func TestCompilerBuildCompiledRules(t *testing.T) {
	var src strings.Builder
	src.WriteString("package authz\n\n")
	for i := range 10 { // the fewest rules a rule set is compiled with
		fmt.Fprintf(&src, "allow if input.user == \"user-%d\"\n", i)
	}
	for _, tc := range []struct {
		generated, enabled bool
		options            bool // set by options rather than in the manifest, not as a bundle
	}{
		{generated: true, enabled: true},
		{enabled: true},
		{generated: true},
		{generated: true, enabled: true, options: true},
		{enabled: true, options: true},
	} {
		t.Run(fmt.Sprintf("generated=%v,compiled=%v,options=%v", tc.generated, tc.enabled, tc.options), func(t *testing.T) {
			files := map[string]string{"authz.rego": src.String()}
			if !tc.options {
				files[".manifest"] = fmt.Sprintf(`{"generated": %v, "compiled": %v}`, tc.generated, tc.enabled)
			}
			test.WithTempFS(files, func(root string) {
				buf, dbg := bytes.NewBuffer(nil), bytes.NewBuffer(nil)
				c := New().WithRegoVersion(ast.RegoV1).WithPaths(root).WithAsBundle(!tc.options).
					WithOutput(buf).WithDebug(dbg)
				if tc.options {
					c = c.WithGenerated(tc.generated).WithCompiledRules(tc.enabled)
				}
				err := c.Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				b, err := bundle.NewReader(buf).WithCompiledRules(true).Read()
				if err != nil {
					t.Fatal(err)
				}
				// The reader leaves the rules of compiled rule sets out.
				if parsed := len(b.Modules[0].Parsed.Rules); (parsed == 0) != tc.enabled {
					t.Fatalf("expected compiled rules to be used: %v, got %d parsed rules", tc.enabled, parsed)
				}
				if !tc.enabled {
					return
				}
				_, sets, err := compiledrules.Read(b.CompiledRules, func(string) []byte { return b.Modules[0].Raw })
				if err != nil {
					t.Fatal(err)
				}
				r, err := sets[0].Rules.Rule(3)
				if err != nil {
					t.Fatal(err)
				}
				if tc.generated && r.Location != nil || !tc.generated && (r.Location == nil || r.Location.Row != 6 || r.Location.File != b.Modules[0].Path) {
					t.Errorf("expected a location: %v, got %v", !tc.generated, r.Location)
				}
				if logged := strings.Contains(dbg.String(), "compiled rules: compiling data.authz.allow (10 rules)"); logged != tc.enabled {
					t.Errorf("expected the rule set to be logged: %v, got %q", tc.enabled, dbg.String())
				}
			})
		})
	}
}

func TestCompilerOptimizationL2PreservesRuleConflicts(t *testing.T) {
	tests := []struct {
		note          string
		policy        string
		data          string
		entrypoint    string
		query         string
		conflictInput map[string]any
		okInput       map[string]any
		okExpected    any
	}{
		{
			note: "partial object rules: data grant + input deny",
			policy: `package authz
default allow := false
flags[k] := true if { some k in data.allow_keys }
flags[k] := false if { some k in input.deny_keys }
allow if { flags.read == true }`,
			data:          `{"allow_keys": ["read", "list"]}`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"deny_keys": []any{"read"}},
			okInput:       map[string]any{"deny_keys": []any{"write"}},
			okExpected:    true,
		},
		{
			note: "partial object rules: input-only grant + revoke",
			policy: `package authz
default allow := false
perms[k] := true if { some k in input.grants }
perms[k] := false if { some k in input.revokes }
allow if { perms.read == true }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"grants": []any{"read"}, "revokes": []any{"read"}},
			okInput:       map[string]any{"grants": []any{"read"}, "revokes": []any{"write"}},
			okExpected:    true,
		},
		{
			note: "complete rules: conflicting string definitions",
			policy: `package authz
default allow := false
role := "admin" if { input.a }
role := "guest" if { input.b }
allow if { role == "admin" }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"a": true, "b": true},
			okInput:       map[string]any{"a": true, "b": false},
			okExpected:    true,
		},
		{
			note: "mixed ref-head and dynamic partial object rules",
			policy: `package authz
default allow := false
flags.read := true if { input.a }
flags[k] := false if { some k in input.deny_keys }
allow if { flags.read == true }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"a": true, "deny_keys": []any{"read"}},
			okInput:       map[string]any{"a": true, "deny_keys": []any{"write"}},
			okExpected:    true,
		},
		{
			note: "complete rules: else branch disagrees with sibling rule",
			policy: `package authz
default allow := false
role := "admin" if { input.a } else := "guest" if { input.b }
role := "admin" if { input.c }
allow if { role == "admin" }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"a": false, "b": true, "c": true},
			okInput:       map[string]any{"a": true, "b": false, "c": true},
			okExpected:    true,
		},
		{
			note: "single complete rule iterating over input via some-in",
			policy: `package authz
default allow := false
role := v if { some v in input.roles }
allow if { role == "admin" }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"roles": []any{"admin", "guest"}},
			okInput:       map[string]any{"roles": []any{"admin"}},
			okExpected:    true,
		},
		{
			note: "single complete rule iterating over input via wildcard",
			policy: `package authz
default allow := false
role := input.roles[_]
allow if { role == "admin" }`,
			entrypoint:    "authz/allow",
			query:         "data.authz.allow",
			conflictInput: map[string]any{"roles": []any{"admin", "guest"}},
			okInput:       map[string]any{"roles": []any{"admin"}},
			okExpected:    true,
		},
		{
			note: "single partial object rule iterating over input",
			policy: `package authz
default allow := false
flags[item.k] := item.v if { some item in input.items }
allow if { flags.read == true }`,
			entrypoint: "authz/allow",
			query:      "data.authz.allow",
			conflictInput: map[string]any{
				"items": []any{
					map[string]any{"k": "read", "v": true},
					map[string]any{"k": "read", "v": false},
				},
			},
			okInput: map[string]any{
				"items": []any{
					map[string]any{"k": "read", "v": true},
				},
			},
			okExpected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			files := map[string]string{
				"authz.rego": tc.policy,
			}
			if tc.data != "" {
				files["data.json"] = tc.data
			}

			test.WithTestFS(files, true, func(root string, fsys fs.FS) {
				var buf bytes.Buffer
				compiler := New().
					WithRegoVersion(ast.RegoV1).
					WithFS(fsys).
					WithPaths(root).
					WithOptimizationLevel(2).
					WithEntrypoints(tc.entrypoint).
					WithOutput(&buf)

				if err := compiler.Build(t.Context()); err != nil {
					t.Fatalf("unexpected build error: %v", err)
				}

				b, err := bundle.NewReader(&buf).Read()
				if err != nil {
					t.Fatalf("unexpected bundle read error: %v", err)
				}

				// Conflicting input must raise eval_conflict_error, matching -O=0/-O=1.
				_, err = rego.New(
					rego.Query(tc.query),
					rego.ParsedBundle("optimized", &b),
					rego.Input(tc.conflictInput),
				).Eval(t.Context())
				if err == nil {
					t.Fatalf("expected conflict error on input %v, got nil (optimized modules: %v)", tc.conflictInput, b.Modules)
				}
				topErr, ok := errors.AsType[*topdown.Error](err)
				if !ok || topErr.Code != topdown.ConflictErr {
					t.Fatalf("expected topdown %q error, got: %v", topdown.ConflictErr, err)
				}

				// Non-conflicting input must still evaluate to the expected value.
				rs, err := rego.New(
					rego.Query(tc.query),
					rego.ParsedBundle("optimized", &b),
					rego.Input(tc.okInput),
				).Eval(t.Context())
				if err != nil {
					t.Fatalf("unexpected eval error on non-conflicting input %v: %v", tc.okInput, err)
				}
				if len(rs) != 1 || len(rs[0].Expressions) != 1 || rs[0].Expressions[0].Value != tc.okExpected {
					t.Fatalf("expected %v, got %v", tc.okExpected, rs)
				}
			})
		})
	}
}

func TestCompilerOptimizationL2InlinesNonConflictingRules(t *testing.T) {
	tests := []struct {
		note          string
		policy        string
		data          string
		inlinedRule   string
		input         map[string]any
		expectedValue any
	}{
		{
			note: "multi-rule boolean rules agree on true",
			policy: `package authz
default allow := false
ok if { input.a }
ok if { input.b }
allow if { ok }`,
			inlinedRule:   "ok",
			input:         map[string]any{"a": false, "b": true},
			expectedValue: true,
		},
		{
			note: "disjoint ground-key partial object rules",
			policy: `package authz
default allow := false
headers["x-a"] := "1" if { input.a }
headers["x-b"] := "2" if { input.b }
allow if { headers["x-a"] == "1" }`,
			inlinedRule:   "headers",
			input:         map[string]any{"a": true, "b": true},
			expectedValue: true,
		},
		{
			note: "partial set rules never conflict",
			policy: `package authz
default allow := false
roles contains "admin" if { input.a }
roles contains "guest" if { input.b }
allow if { "admin" in roles }`,
			inlinedRule:   "roles",
			input:         map[string]any{"a": true, "b": true},
			expectedValue: true,
		},
		{
			note: "single-rule lookup without iteration",
			policy: `package authz
default allow := false
user := data.users[input.id]
allow if { user == "alice" }`,
			data:          `{"users": {"u1": "alice", "u2": "bob"}}`,
			inlinedRule:   "user",
			input:         map[string]any{"id": "u1"},
			expectedValue: true,
		},
		{
			note: "single-rule array comprehension produces a single deterministic value",
			policy: `package authz
default allow := false
names := [x | some x in input.items]
allow if { count(names) > 0 }`,
			inlinedRule:   "names",
			input:         map[string]any{"items": []any{"a", "b"}},
			expectedValue: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			files := map[string]string{
				"authz.rego": tc.policy,
			}
			if tc.data != "" {
				files["data.json"] = tc.data
			}

			test.WithTestFS(files, true, func(root string, fsys fs.FS) {
				var buf bytes.Buffer
				compiler := New().
					WithRegoVersion(ast.RegoV1).
					WithFS(fsys).
					WithPaths(root).
					WithOptimizationLevel(2).
					WithEntrypoints("authz/allow").
					WithOutput(&buf)

				if err := compiler.Build(t.Context()); err != nil {
					t.Fatalf("unexpected build error: %v", err)
				}

				// The optimized module for the entrypoint should have inlined tc.inlinedRule
				// rather than generating a support rule for it.
				for _, mf := range compiler.bundle.Modules {
					if !strings.HasPrefix(mf.URL, "/optimized/") {
						continue
					}
					for _, rule := range mf.Parsed.Rules {
						if rule.Head.Ref().String() == tc.inlinedRule {
							t.Fatalf("expected rule %q to remain inlined under -O=2, but found support rule in %s:\n%v", tc.inlinedRule, mf.URL, mf.Parsed)
						}
					}
				}

				b, err := bundle.NewReader(&buf).Read()
				if err != nil {
					t.Fatalf("unexpected bundle read error: %v", err)
				}
				rs, err := rego.New(
					rego.Query("data.authz.allow"),
					rego.ParsedBundle("optimized", &b),
					rego.Input(tc.input),
				).Eval(t.Context())
				if err != nil {
					t.Fatalf("unexpected eval error: %v", err)
				}
				if len(rs) != 1 || len(rs[0].Expressions) != 1 || rs[0].Expressions[0].Value != tc.expectedValue {
					t.Fatalf("expected %v, got %v", tc.expectedValue, rs)
				}
			})
		})
	}
}
