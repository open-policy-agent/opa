// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package bundle

import (
	"fmt"
	"testing"

	"github.com/open-policy-agent/opa/internal/file/archive"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/logging"
	"github.com/open-policy-agent/opa/v1/metrics"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/disk"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
)

// A second bundle must not change data under the first bundle's root.
func TestActivateKeepsDataOfOtherRoots(t *testing.T) {
	cases := []struct {
		note, owner, other, file, content string
	}{
		{"control", "b", "mine", "/mine/data.json", `{"k": 1}`},
		{"encoded root, data", "b", "%62", "/%62/data.json", `{"allow": true}`},
		{"encoded root, no data", "b", "%62", "", ""},
		{"encoded root, delta", "b", "%62", "/patch.json", `{"data": [{"op": "upsert", "path": "/%62/allow", "value": true}]}`},
		{"empty object outside root", "foo", "mine", "/foo/data.json", `{}`},
		{"file above sibling root", "a/c", "a/b", "/a/data.json", `{"b": {}}`},
		{"string prefix of a root", "a/foo", "a/foobar", "/a/data.json", `{"foo": null}`},
		{"non-object above root", "foo/bar", "foo/foo", "/foo/data.json", `"x"`},
	}

	for _, lazy := range []bool{false, true} {
		for _, onDisk := range []bool{false, true} {
			for _, tc := range cases {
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
					read := func() string {
						v, err := storage.ReadOne(ctx, store, storage.MustParsePath("/"+tc.owner))
						return fmt.Sprint(v, err)
					}

					if err := activate("owner", tc.owner, "/"+tc.owner+"/data.json", `{"allow": false}`); err != nil {
						t.Fatal(err)
					}
					before := read()
					// The second bundle may be rejected. Either way the owner's data stays.
					t.Log(activate("other", tc.other, tc.file, tc.content))
					if after := read(); after != before {
						t.Fatalf("owner data changed: before %s, after %s", before, after)
					}
				})
			}
		}
	}
}
