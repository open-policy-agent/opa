// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"errors"
	"slices"

	"github.com/open-policy-agent/opa/v1/ast"
)

var errBadPath = errors.New("bad document path")

func mergeTermWithValues(exist *ast.Term, pairs [][2]*ast.Term) (*ast.Term, error) {
	result := exist
	for _, pair := range pairs {
		if err := ast.IsValidImportPath(pair[0].Value); err != nil {
			return nil, errBadPath
		}
		result = setTermPath(result, pair[0].Value.(ast.Ref)[1:], pair[1])
	}
	return result, nil
}

func setTermPath(curr *ast.Term, path ast.Ref, val *ast.Term) *ast.Term {
	if len(path) == 0 {
		return val
	}
	if curr == nil {
		return makeTree(path, val)
	}
	obj, ok := curr.Value.(ast.Object)
	if !ok {
		return makeTree(path, val)
	}
	nextVal := setTermPath(obj.Get(path[0]), path[1:], val)
	return ast.NewTerm(shallowCopyObjectWith(obj, path[0], nextVal))
}

func shallowCopyObjectWith(obj ast.Object, key, val *ast.Term) ast.Object {
	elems := make([][2]*ast.Term, 0, obj.Len()+1)
	replaced := false
	obj.Foreach(func(k, v *ast.Term) {
		if !replaced && ast.KeyHashEqual(k.Value, key.Value) {
			v, replaced = val, true
		}
		elems = append(elems, ast.Item(k, v))
	})
	if !replaced {
		elems = append(elems, ast.Item(key, val))
	}
	return ast.NewObject(elems...)
}

// makeTree returns an object that represents a document where the value v is
// the leaf and elements in k represent intermediate objects.
func makeTree(k ast.Ref, v *ast.Term) *ast.Term {
	for _, v0 := range slices.Backward(k) {
		v = ast.ObjectTerm(ast.Item(v0, v))
	}
	return v
}
