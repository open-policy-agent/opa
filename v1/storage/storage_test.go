package storage_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
)

func TestNonEmpty(t *testing.T) {

	cases := []struct {
		content string
		path    string
		exp     bool
	}{
		{
			content: `{}`,
			path:    "a/b/c",
			exp:     false,
		},
		{
			content: `{"a": {}}`,
			path:    "a/b/c",
			exp:     false,
		},
		{
			content: `{"a": {"b": {}}}`,
			path:    "a/b/c",
			exp:     false,
		},
		{
			content: `{"a": {"b": {"c": {}}}}`,
			path:    "a/b/c",
			exp:     true,
		},
		{
			content: `{"a": {"b": "x"}}`,
			path:    "a/b/c",
			exp:     true,
		},
		{
			content: `{"a": "x"}`,
			path:    "a/b/c",
			exp:     true,
		},
	}

	ctx := t.Context()

	for _, tc := range cases {
		t.Run(tc.content, func(t *testing.T) {
			store := inmem.NewFromReader(bytes.NewBufferString(tc.content))
			err := storage.Txn(ctx, store, storage.TransactionParams{}, func(txn storage.Transaction) error {
				nonEmpty, err := storage.NonEmpty(ctx, store, txn)(strings.Split(tc.path, "/"))
				if err != nil {
					t.Fatal(err)
				}
				if nonEmpty != tc.exp {
					t.Errorf("Expected %v for %v on %v but got %v", tc.exp, tc.path, tc.content, nonEmpty)
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}

}

type nonEmpty struct {
	storage.Store
}

func (*nonEmpty) NonEmpty(context.Context, storage.Transaction) func([]string) (bool, error) {
	return func([]string) (bool, error) {
		return true, nil
	}
}

func TestNonEmptyer(t *testing.T) {
	ctx := t.Context()
	ne := &nonEmpty{inmem.New()}

	for _, path := range []string{"a", "a/b/c"} {
		err := storage.Txn(ctx, ne, storage.TransactionParams{}, func(txn storage.Transaction) error {
			nonEmpty, err := storage.NonEmpty(ctx, ne, txn)(strings.Split(path, "/"))
			if err != nil {
				t.Fatal(err)
			}
			if !nonEmpty {
				t.Errorf("Expected true for %v but got false", path)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
}

// exister answers Exists itself. Its embedded Store is nil, so any fallback to
// Read panics.
type exister struct {
	storage.Store
	exists bool
	err    error
}

func (e *exister) Exists(context.Context, storage.Transaction, storage.Path) (bool, error) {
	return e.exists, e.err
}

// readOnly hides the optional interfaces of the store it wraps.
type readOnly struct {
	storage.Store
}

func TestExists(t *testing.T) {
	ctx := t.Context()
	internalErr := &storage.Error{Code: storage.InternalErr, Message: "boom"}

	t.Run("exister", func(t *testing.T) {
		cases := []struct {
			note    string
			store   *exister
			exp     bool
			wantErr error
		}{
			{note: "exists", store: &exister{exists: true}, exp: true},
			{note: "missing", store: &exister{exists: false}},
			{note: "not found error", store: &exister{exists: true, err: &storage.Error{Code: storage.NotFoundErr}}},
			{note: "other error", store: &exister{exists: true, err: internalErr}, wantErr: internalErr},
		}
		for _, tc := range cases {
			t.Run(tc.note, func(t *testing.T) {
				exists, err := storage.Exists(ctx, tc.store, nil, storage.Path{"a"})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
				if exists != tc.exp {
					t.Errorf("expected %v, got %v", tc.exp, exists)
				}
			})
		}
	})

	t.Run("read fallback", func(t *testing.T) {
		store := readOnly{inmem.NewFromObject(map[string]any{"a": map[string]any{"b": "c"}})}
		cases := []struct {
			path string
			exp  bool
		}{
			{path: "/a", exp: true},
			{path: "/a/b", exp: true},
			{path: "/a/b/c"},
			{path: "/x"},
		}
		for _, tc := range cases {
			err := storage.Txn(ctx, store, storage.TransactionParams{}, func(txn storage.Transaction) error {
				exists, err := storage.Exists(ctx, store, txn, storage.MustParsePath(tc.path))
				if err != nil {
					return err
				}
				if exists != tc.exp {
					t.Errorf("%s: expected %v, got %v", tc.path, tc.exp, exists)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	})
}
