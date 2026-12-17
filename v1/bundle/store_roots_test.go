// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package bundle

import (
	"fmt"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/internal/file/archive"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/logging"
	"github.com/open-policy-agent/opa/v1/metrics"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/disk"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
)

// A second bundle must activate successfully, update its own root, and leave
// data under another bundle's root unchanged.
func TestActivateKeepsDataOfOtherRoots(t *testing.T) {
	cases := []struct {
		note, owner, other, file, content, otherPath string
		wantOtherMissing                             bool
		lazyOnly                                     bool
		wantErr                                      bool
	}{
		{"control", "b", "mine", "/mine/data.json", `{"allow": true}`, "/mine/allow", false, false, false},
		{"standard data path", "owner", "b", "/b/data.json", `{"allow": true}`, "/b/allow", false, false, false},
		{"root with no data", "owner", "b", "", "", "/b/allow", true, false, false},
		{"empty object under root", "owner", "mine", "/mine/data.json", `{}`, "/mine/allow", true, false, false},
		{"delta under root", "owner", "b", "/patch.json", `{"data": [{"op": "upsert", "path": "/b/allow", "value": true}]}`, "/b/allow", false, false, false},
		{"encoded root data", "b", "%62", "/%62/data.json", `{"allow": true}`, "/%62/allow", false, false, false},
		{"encoded root with no data", "b", "%62", "", "", "/%62/allow", true, false, false},
		{"encoded root delta", "b", "%62", "/patch.json", `{"data": [{"op": "upsert", "path": "/%2562/allow", "value": true}]}`, "/%62/allow", false, false, false},
		{"file above sibling root", "a/c", "a/b", "/a/data.json", `{"b": {"allow": true}}`, "/a/b/allow", false, false, false},
		{"string prefix of a root", "a/foo", "a/foobar", "/a/data.json", `{"foobar": {"allow": true}}`, "/a/foobar/allow", false, false, false},
		{"non-object above root", "foo/bar", "foo/foo", "/foo/data.json", `"x"`, "/foo/foo/allow", true, false, true},
		{"array above root", "foo/bar", "foo/foo", "/foo/data.json", `[]`, "/foo/foo/allow", true, false, true},
		{"null above root", "foo/bar", "foo/foo", "/foo/data.json", `null`, "/foo/foo/allow", true, true, false},
		{"nested object above root", "foo/bar", "foo/foo", "/foo/data.json", `{"foo": {"allow": true}}`, "/foo/foo/allow", false, true, false},
	}

	for _, lazy := range []bool{false, true} {
		for _, onDisk := range []bool{false, true} {
			for _, tc := range cases {
				if tc.lazyOnly && !lazy {
					continue
				}
				t.Run(fmt.Sprintf("lazy=%v/disk=%v/%s", lazy, onDisk, tc.note), func(t *testing.T) {
					ctx, store := t.Context(), inmem.New()
					if onDisk {
						s := must(disk.New(ctx, logging.NewNoOpLogger(), nil, disk.Options{Dir: t.TempDir()}))(t)
						t.Cleanup(func() { _ = s.Close(ctx) })
						store = s
					}

					activate := func(name, root, file, content string) error {
						files := [][2]string{{"/.manifest", fmt.Sprintf(`{"roots": [%q]}`, root)}}
						if file != "" {
							files = append(files, [2]string{file, content})
						}
						b, err := NewCustomReader(NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")).
							WithLazyLoadingMode(lazy).WithBundleName(name).Read()
						if err != nil {
							return err
						}
						return storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
							return Activate(&ActivateOpts{Ctx: ctx, Store: store, Txn: txn, TxnCtx: storage.NewContext(),
								Compiler: ast.NewCompiler(), Metrics: metrics.New(), Bundles: map[string]*Bundle{name: &b}})
						})
					}
					read := func(path string) (any, error) {
						return storage.ReadOne(ctx, store, storage.MustParsePath(path))
					}

					if err := activate("owner", tc.owner, "/"+tc.owner+"/data.json", `{"owner": true}`); err != nil {
						t.Fatalf("activate owner bundle: %v", err)
					}
					if value, err := read("/" + tc.owner + "/owner"); err != nil || value != true {
						t.Fatalf("owner data before second activation = (%v, %v), want (true, nil)", value, err)
					}

					err := activate("other", tc.other, tc.file, tc.content)
					if tc.wantErr {
						if err == nil || !strings.Contains(err.Error(), "do not permit data at path") {
							t.Fatalf("activate second bundle: got error %v, want root validation error", err)
						}
					} else if err != nil {
						t.Fatalf("activate second bundle: %v", err)
					}

					if value, err := read("/" + tc.owner + "/owner"); err != nil || value != true {
						t.Fatalf("owner data after second activation = (%v, %v), want (true, nil)", value, err)
					}
					value, err := read(tc.otherPath)
					if tc.wantOtherMissing {
						if !storage.IsNotFound(err) {
							t.Fatalf("second bundle data at %s = (%v, %v), want not found", tc.otherPath, value, err)
						}
					} else if err != nil || value != true {
						t.Fatalf("second bundle data at %s = (%v, %v), want (true, nil)", tc.otherPath, value, err)
					}
				})
			}
		}
	}
}

func TestActivateDiskAndInmemAgreeOnOwnerPreservation(t *testing.T) {
	for _, onDisk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", onDisk), func(t *testing.T) {
			ctx, store := t.Context(), inmem.New()
			if onDisk {
				s, err := disk.New(ctx, logging.NewNoOpLogger(), nil, disk.Options{Dir: t.TempDir()})
				if err != nil {
					t.Fatalf("create disk store: %v", err)
				}
				t.Cleanup(func() { _ = s.Close(ctx) })
				store = s
			}

			activate := func(name, root, file, content string) error {
				files := [][2]string{{"/.manifest", fmt.Sprintf(`{"roots": [%q]}`, root)}}
				if file != "" {
					files = append(files, [2]string{file, content})
				}
				b, err := NewCustomReader(NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")).
					WithLazyLoadingMode(true).WithBundleName(name).Read()
				if err != nil {
					return err
				}
				return storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
					return Activate(&ActivateOpts{Ctx: ctx, Store: store, Txn: txn, TxnCtx: storage.NewContext(),
						Compiler: ast.NewCompiler(), Metrics: metrics.New(), Bundles: map[string]*Bundle{name: &b}})
				})
			}

			if err := activate("owner", "foo/bar", "/foo/bar/data.json", `{"allow": false}`); err != nil {
				t.Fatalf("activate owner bundle: %v", err)
			}
			activationErr := activate("other", "foo/foo", "/foo/data.json", `"x"`)
			t.Logf("second activation error: %v", activationErr)
			if activationErr == nil || !strings.Contains(activationErr.Error(), "do not permit data at path") {
				t.Errorf("activate second bundle: got error %v, want root validation error", activationErr)
			}
			value, readErr := storage.ReadOne(ctx, store, storage.MustParsePath("/foo/bar/allow"))
			t.Logf("owner value after second activation = (%v, %v)", value, readErr)
			if readErr != nil || value != false {
				t.Errorf("owner value after second activation = (%v, %v), want (false, nil)", value, readErr)
			}
		})
	}
}

func TestBundleReadRejectsEncodedPatchPathOutsideLiteralRoot(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		for _, onDisk := range []bool{false, true} {
			t.Run(fmt.Sprintf("lazy=%v/disk=%v", lazy, onDisk), func(t *testing.T) {
				ctx, store := t.Context(), inmem.New()
				if onDisk {
					s := must(disk.New(ctx, logging.NewNoOpLogger(), nil, disk.Options{Dir: t.TempDir()}))(t)
					t.Cleanup(func() { _ = s.Close(ctx) })
					store = s
				}
				if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
					return store.Write(ctx, txn, storage.AddOp, storage.RootPath, map[string]any{"b": map[string]any{"owner": true}})
				}); err != nil {
					t.Fatalf("seed owner bundle: %v", err)
				}

				files := [][2]string{
					{"/.manifest", `{"roots": ["%62"]}`},
					{"/patch.json", `{"data": [{"op": "upsert", "path": "/%62/allow", "value": true}]}`},
				}
				_, err := NewCustomReader(NewTarballLoaderWithBaseURL(archive.MustWriteTarGz(files), "")).
					WithLazyLoadingMode(lazy).WithBundleName("other").Read()
				if err == nil || !strings.Contains(err.Error(), "do not permit data patch") {
					t.Fatalf("Read() error = %v, want data patch rejected for roots", err)
				}
				value, readErr := storage.ReadOne(ctx, store, storage.MustParsePath("/b/owner"))
				if readErr != nil || value != true {
					t.Fatalf("owner data after rejected bundle read = (%v, %v), want (true, nil)", value, readErr)
				}
			})
		}
	}
}

func TestWriteEraseDataUseLiteralRootSegments(t *testing.T) {
	for _, onDisk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", onDisk), func(t *testing.T) {
			ctx, store := t.Context(), inmem.New()
			if onDisk {
				s := must(disk.New(ctx, logging.NewNoOpLogger(), nil, disk.Options{Dir: t.TempDir()}))(t)
				t.Cleanup(func() { _ = s.Close(ctx) })
				store = s
			}
			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return store.Write(ctx, txn, storage.AddOp, storage.RootPath, map[string]any{"b": map[string]any{"allow": false}})
			}); err != nil {
				t.Fatalf("seed other root: %v", err)
			}

			data := map[string]any{
				"%62": map[string]any{"allow": true},
			}
			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return writeData(ctx, store, txn, []string{"%62"}, data)
			}); err != nil {
				t.Fatalf("writeData(): %v", err)
			}
			assertStoredValue := func(path string, want any) {
				t.Helper()
				got, err := storage.ReadOne(ctx, store, storage.MustParsePath(path))
				if err != nil || got != want {
					t.Fatalf("read %s = (%v, %v), want (%v, nil)", path, got, err, want)
				}
			}
			assertStoredValue("/%62/allow", true)
			assertStoredValue("/b/allow", false)

			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return eraseData(ctx, store, txn, map[string]struct{}{"%62": {}})
			}); err != nil {
				t.Fatalf("eraseData(): %v", err)
			}
			if _, err := storage.ReadOne(ctx, store, storage.MustParsePath("/%62/allow")); !storage.IsNotFound(err) {
				t.Fatalf("read erased literal root returned error %v, want not found", err)
			}
			assertStoredValue("/b/allow", false)
		})
	}
}

func TestEraseDataDoesNotTreatStringPrefixAsSameRoot(t *testing.T) {
	for _, onDisk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", onDisk), func(t *testing.T) {
			ctx, store := t.Context(), inmem.New()
			if onDisk {
				s := must(disk.New(ctx, logging.NewNoOpLogger(), nil, disk.Options{Dir: t.TempDir()}))(t)
				t.Cleanup(func() { _ = s.Close(ctx) })
				store = s
			}
			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return store.Write(ctx, txn, storage.AddOp, storage.RootPath, map[string]any{
					"a": map[string]any{
						"foo":    map[string]any{"keep": false},
						"foobar": map[string]any{"keep": false},
					},
				})
			}); err != nil {
				t.Fatalf("seed roots: %v", err)
			}
			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return writeData(ctx, store, txn, []string{"a/foo"}, map[string]any{"a": map[string]any{"foo": map[string]any{"allow": true}}})
			}); err != nil {
				t.Fatalf("writeData(): %v", err)
			}
			got, err := storage.ReadOne(ctx, store, storage.MustParsePath("/a/foo/allow"))
			if err != nil || got != true {
				t.Fatalf("read /a/foo/allow before erase = (%v, %v), want (true, nil)", got, err)
			}
			if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
				return eraseData(ctx, store, txn, map[string]struct{}{"a/foo": {}})
			}); err != nil {
				t.Fatalf("eraseData(): %v", err)
			}
			got, err = storage.ReadOne(ctx, store, storage.MustParsePath("/a/foobar/keep"))
			if err != nil || got != false {
				t.Fatalf("read /a/foobar/keep = (%v, %v), want (false, nil)", got, err)
			}
			if _, err := storage.ReadOne(ctx, store, storage.MustParsePath("/a/foo/allow")); !storage.IsNotFound(err) {
				t.Fatalf("owner root was not erased, error = %v", err)
			}
		})
	}
}

func TestInmemTruncateUsesLiteralBasePathSegments(t *testing.T) {
	ctx, store := t.Context(), inmem.New()
	if err := storage.Txn(ctx, store, storage.WriteParams, func(txn storage.Transaction) error {
		return store.Write(ctx, txn, storage.AddOp, storage.RootPath, map[string]any{
			"b":   map[string]any{"keep": false},
			"%62": map[string]any{"keep": false},
		})
	}); err != nil {
		t.Fatal(err)
	}

	params := storage.TransactionParams{Write: true, BasePaths: []string{"%62"}, Context: storage.NewContext()}
	if err := storage.Txn(ctx, store, params, func(txn storage.Transaction) error {
		return store.Truncate(ctx, txn, params, NewIterator([]Raw{{Path: "%62/data.json", Value: []byte(`{"allow": true}`)}}))
	}); err != nil {
		t.Fatalf("Truncate(): %v", err)
	}
	for path, want := range map[string]any{"/%62/allow": true, "/b/keep": false} {
		got, err := storage.ReadOne(ctx, store, storage.MustParsePath(path))
		if err != nil || got != want {
			t.Fatalf("read %s = (%v, %v), want (%v, nil)", path, got, err, want)
		}
	}
}

func TestRootPathsContainSegments(t *testing.T) {
	cases := []struct {
		name     string
		roots    []string
		segments []string
		want     bool
	}{
		{"nested path", []string{"a/b"}, []string{"a", "b", "c"}, true},
		{"string prefix is not a segment", []string{"a/b"}, []string{"a", "bc"}, false},
		{"literal percent segment", []string{"%62"}, []string{"%62", "child"}, true},
		{"decoded value is distinct", []string{"%62"}, []string{"b", "child"}, false},
		{"encoded slash remains within a literal segment", []string{"a%2Fb"}, []string{"a%2Fb", "child"}, true},
		{"encoded slash does not become a separator", []string{"a%2Fb"}, []string{"a", "b", "child"}, false},
		{"encoded percent is literal", []string{"%25"}, []string{"%25", "child"}, true},
		{"percent escape case is significant", []string{"a%2Fb"}, []string{"a%2fb", "child"}, false},
		{"empty segment is preserved", []string{"a//b"}, []string{"a", "", "b", "child"}, true},
		{"dot segment is literal", []string{"."}, []string{".", "child"}, true},
		{"dot dot segment is literal", []string{".."}, []string{"..", "child"}, true},
		{"trailing slash is an empty segment", []string{"a/"}, []string{"a", "", "child"}, true},
		{"empty root", []string{""}, []string{"anything"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rootPathsContainSegments(tc.roots, tc.segments); got != tc.want {
				t.Fatalf("rootPathsContainSegments(%v, %v) = %v, want %v", tc.roots, tc.segments, got, tc.want)
			}
		})
	}
}

func TestValidateAndInjectDefaultsDataPatchRoots(t *testing.T) {
	cases := []struct {
		name  string
		root  string
		path  string
		valid bool
	}{
		{"patch inside root", "foo/bar", "/foo/bar/allow", true},
		{"patch path escaped to root segment", "foo/bar", "/foo/%62ar/allow", true},
		{"patch path JSON Pointer tilde escape", "foo~bar", "/foo~0bar/allow", true},
		{"JSON Pointer escaped separator cannot cross root", "a~1b", "/a~1b/allow", false},
		{"patch outside root", "foo/bar", "/foo/baz/allow", false},
		{"literal percent root encoded in patch", "%62", "/%2562/allow", true},
		{"literal percent root with other segment", "%62", "/%62/allow", false},
		{"invalid percent escape", "%", "/%zz/allow", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &Bundle{
				Manifest:        Manifest{Roots: &[]string{tc.root}},
				Patch:           Patch{Data: []PatchOperation{{Op: "upsert", Path: tc.path, Value: true}}},
				lazyLoadingMode: true,
			}
			err := b.Manifest.validateAndInjectDefaults(b)
			if (err == nil) != tc.valid {
				t.Fatalf("validateAndInjectDefaults() error = %v, valid = %v", err, tc.valid)
			}
		})
	}
}

func TestGetFileStoragePathUsesLiteralPathSemantics(t *testing.T) {
	got, err := getFileStoragePath("foo%20bar/data.json")
	if err != nil {
		t.Fatal(err)
	}
	want := storage.Path{"foo%20bar"}
	if !got.Equal(want) {
		t.Fatalf("getFileStoragePath() = %v, want %v", got, want)
	}
}
