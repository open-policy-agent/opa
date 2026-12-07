// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package storage

import (
	"context"

	"github.com/open-policy-agent/opa/v1/ast"
)

// NewTransactionOrDie is a helper function to create a new transaction. If the
// storage layer cannot create a new transaction, this function will panic. This
// function should only be used for tests.
func NewTransactionOrDie(ctx context.Context, store Store, params ...TransactionParams) Transaction {
	txn, err := store.NewTransaction(ctx, params...)
	if err != nil {
		panic(err)
	}
	return txn
}

// ReadOne is a convenience function to read a single value from the provided Store. It
// will create a new Transaction to perform the read with, and clean up after itself
// should an error occur.
func ReadOne(ctx context.Context, store Store, path Path) (any, error) {
	txn, err := store.NewTransaction(ctx)
	if err != nil {
		return nil, err
	}
	defer store.Abort(ctx, txn)

	return store.Read(ctx, txn, path)
}

// WriteOne is a convenience function to write a single value to the provided Store. It
// will create a new Transaction to perform the write with, and clean up after itself
// should an error occur.
func WriteOne(ctx context.Context, store Store, op PatchOp, path Path, value any) error {
	txn, err := store.NewTransaction(ctx, WriteParams)
	if err != nil {
		return err
	}

	if err := store.Write(ctx, txn, op, path, value); err != nil {
		store.Abort(ctx, txn)
		return err
	}

	return store.Commit(ctx, txn)
}

// MakeDir inserts an empty object at path. If the parent path does not exist,
// MakeDir will create it recursively.
func MakeDir(ctx context.Context, store Store, txn Transaction, path Path) error {

	// Allow the Store implementation to deal with this in its own way.
	if md, ok := store.(MakeDirer); ok {
		return md.MakeDir(ctx, txn, path)
	}

	if len(path) == 0 {
		return nil
	}

	node, err := store.Read(ctx, txn, path)
	if err != nil {
		if !IsNotFound(err) {
			return err
		}

		if err := MakeDir(ctx, store, txn, path[:len(path)-1]); err != nil {
			return err
		}

		return store.Write(ctx, txn, AddOp, path, map[string]any{})
	}

	if _, ok := node.(map[string]any); ok {
		return nil
	}

	if _, ok := node.(ast.Object); ok {
		return nil
	}

	return writeConflictError(path)
}

// Txn is a convenience function that executes f inside a new transaction
// opened on the store. If the function returns an error, the transaction is
// aborted and the error is returned. Otherwise, the transaction is committed
// and the result of the commit is returned.
func Txn(ctx context.Context, store Store, params TransactionParams, f func(Transaction) error) error {

	txn, err := store.NewTransaction(ctx, params)
	if err != nil {
		return err
	}

	if err := f(txn); err != nil {
		store.Abort(ctx, txn)
		return err
	}

	return store.Commit(ctx, txn)
}

// Exists reports whether a value exists at path. Stores implementing Stater
// can answer this without reading the value; otherwise a Read is used.
func Exists(ctx context.Context, store Store, txn Transaction, path Path) (bool, error) {
	s, _ := store.(Stater)
	exists, _, err := stat(ctx, store, s, txn, path)
	return exists, err
}

// stat reports whether a value exists at path and whether it is an object,
// using s, the store's Stater, when it is non-nil and a Read otherwise. A
// NotFound error from either is reported as a missing value with a nil error.
func stat(ctx context.Context, store Store, s Stater, txn Transaction, path Path) (exists, isObject bool, err error) {
	if s != nil {
		exists, isObject, err = s.Stat(ctx, txn, path)
	} else {
		var val any
		val, err = store.Read(ctx, txn, path)
		exists = err == nil
		switch val.(type) {
		case map[string]any, ast.Object:
			isObject = true
		}
	}
	if err != nil {
		if IsNotFound(err) {
			return false, false, nil
		}
		return false, false, err
	}
	return exists, isObject, nil
}

// NonEmpty returns a function that tests if a path is non-empty. A path is
// non-empty if a value exists at the path, or if the longest prefix of the
// path that exists is not an object. Stores implementing NonEmptyer answer
// this themselves; otherwise it is answered with Stat or Read.
func NonEmpty(ctx context.Context, store Store, txn Transaction) func([]string) (bool, error) {
	if md, ok := store.(NonEmptyer); ok {
		return md.NonEmpty(ctx, txn)
	}
	s, _ := store.(Stater)
	return func(path []string) (bool, error) {
		exists, _, err := stat(ctx, store, s, txn, Path(path))
		if err != nil || exists {
			return exists, err
		}
		for i := len(path) - 1; i > 0; i-- {
			exists, isObject, err := stat(ctx, store, s, txn, Path(path[:i]))
			if err != nil {
				return false, err
			}
			if exists {
				return !isObject, nil
			}
		}
		return false, nil
	}
}
