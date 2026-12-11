package bundle

import (
	"context"
	"testing"

	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
)

func readPath(t *testing.T, ctx context.Context, store storage.Store, path storage.Path) any {
	t.Helper()

	txn, err := store.NewTransaction(ctx, storage.TransactionParams{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Abort(ctx, txn)

	value, err := store.Read(ctx, txn, path)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestApplyPatchesUpsertAtRoot(t *testing.T) {
	tests := []struct {
		note  string
		patch PatchOperation
	}{
		{"root slash", PatchOperation{Op: "upsert", Path: "/", Value: "x"}},
		{"empty path", PatchOperation{Op: "upsert", Path: "", Value: "x"}},
		{"only slashes", PatchOperation{Op: "upsert", Path: "///", Value: "x"}},
		{"missing path", PatchOperation{Op: "upsert", Value: "x"}},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			ctx := context.Background()
			store := inmem.New()
			txn, err := store.NewTransaction(ctx, storage.WriteParams)
			if err != nil {
				t.Fatal(err)
			}

			err = applyPatches(ctx, store, txn, []PatchOperation{tc.patch})
			if err != nil {
				store.Abort(ctx, txn)
				return
			}

			if err := store.Commit(ctx, txn); err != nil {
				t.Fatal(err)
			}

			value := readPath(t, ctx, store, storage.RootPath)
			if value != "x" {
				t.Fatalf("expected root value to be replaced, got %v", value)
			}
		})
	}
}

func TestApplyPatchesUpsertNested(t *testing.T) {
	ctx := context.Background()
	store := inmem.New()
	txn, err := store.NewTransaction(ctx, storage.WriteParams)
	if err != nil {
		t.Fatal(err)
	}

	patch := PatchOperation{Op: "upsert", Path: "/a/b", Value: "x"}
	if err := applyPatches(ctx, store, txn, []PatchOperation{patch}); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(ctx, txn); err != nil {
		t.Fatal(err)
	}

	value := readPath(t, ctx, store, storage.MustParsePath("/a/b"))
	if value != "x" {
		t.Fatalf("expected /a/b to be x, got %v", value)
	}
}
