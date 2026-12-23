// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"errors"
	"slices"

	"github.com/open-policy-agent/opa/v1/ast"
)

var (
	errBadPath        = errors.New("bad document path")
	errBadArrayIndex  = errors.New("bad document path: array index must be an integer within the bounds of a known array")
	errNumberNotArray = errors.New("bad document path: number path elements may only index into a known array")
)

func mergeTermWithValues(exist *ast.Term, pairs [][2]*ast.Term) (*ast.Term, error) {
	result := exist
	for _, pair := range pairs {
		if err := validWithTargetPath(pair[0].Value); err != nil {
			return nil, err
		}
		var err error
		result, err = setTermPath(result, pair[0].Value.(ast.Ref)[1:], pair[1])
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// setTermPath returns a copy of curr with val set at path. Containers along
// the path are shallow copied, so curr itself is never modified. Strings
// descend into objects and numbers into arrays; any other value along the
// path is replaced by objects. Number path elements must index into an
// existing array within its bounds, as a with statement cannot change the
// length of an array.
func setTermPath(curr *ast.Term, path ast.Ref, val *ast.Term) (*ast.Term, error) {
	if len(path) == 0 {
		return val, nil
	}
	if curr == nil || !canDescend(curr, path[0]) {
		return makeTreeChecked(path, val)
	}

	switch x := curr.Value.(type) {
	case ast.Object:
		next, err := setTermPath(x.Get(path[0]), path[1:], val)
		if err != nil {
			return nil, err
		}
		return ast.NewTerm(shallowCopyObjectWith(x, path[0], next)), nil
	case *ast.Array:
		idx, err := arrayIndex(x, path[0])
		if err != nil {
			return nil, err
		}
		next, err := setTermPath(x.Elem(idx), path[1:], val)
		if err != nil {
			return nil, err
		}
		return ast.NewTerm(shallowCopyArrayWith(x, idx, next)), nil
	}

	// Unreachable: canDescend guarantees curr is an object or array.
	return nil, errBadPath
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

func shallowCopyArrayWith(arr *ast.Array, idx int, val *ast.Term) *ast.Array {
	elems := make([]*ast.Term, arr.Len())
	for i := range elems {
		elems[i] = arr.Elem(i)
	}
	elems[idx] = val
	return ast.NewArray(elems...)
}

// canDescend returns true if the next path element key can be applied to the
// existing value of node rather than replacing it. Strings descend into
// objects and numbers into arrays. A number on anything other than an array
// is reported as an error by makeTreeChecked.
func canDescend(node *ast.Term, key *ast.Term) bool {
	switch node.Value.(type) {
	case ast.Object:
		_, ok := key.Value.(ast.String)
		return ok
	case *ast.Array:
		_, ok := key.Value.(ast.Numeric)
		return ok
	}
	return false
}

func arrayIndex(arr *ast.Array, key *ast.Term) (int, error) {
	num, ok := key.Value.(ast.Numeric)
	if !ok {
		return 0, errBadPath
	}
	idx, ok := num.Int64()
	if !ok || idx < 0 || idx >= int64(arr.Len()) {
		return 0, errBadArrayIndex
	}
	return int(idx), nil
}

// firstNumberIndex returns the index of the first number element in the with
// target ref, ignoring its root, or -1 if there is none.
func firstNumberIndex(ref ast.Ref) int {
	for i := 1; i < len(ref); i++ {
		if _, ok := ref[i].Value.(ast.Numeric); ok {
			return i
		}
	}
	return -1
}

// makeTreeChecked is like makeTree but refuses paths with number elements, as
// those can only be used to index into an existing array.
func makeTreeChecked(k ast.Ref, v *ast.Term) (*ast.Term, error) {
	for _, x := range k {
		if _, ok := x.Value.(ast.Numeric); ok {
			return nil, errNumberNotArray
		}
	}
	return makeTree(k, v), nil
}

// validWithTargetPath returns an error if v is not a valid with target path
// for the input or data document: it must be input, data, or a ref rooted in
// one of them where every other element is a string or a number.
func validWithTargetPath(v ast.Value) error {
	switch v := v.(type) {
	case ast.Var:
		if !v.Equal(ast.DefaultRootDocument.Value) && !v.Equal(ast.InputRootDocument.Value) {
			return errBadPath
		}
	case ast.Ref:
		if err := validWithTargetPath(v[0].Value); err != nil {
			return err
		}
		for _, x := range v[1:] {
			switch x.Value.(type) {
			case ast.String, ast.Numeric:
			default:
				return errBadPath
			}
		}
	default:
		return errBadPath
	}
	return nil
}

// makeTree returns an object that represents a document where the value v is
// the leaf and elements in k represent intermediate objects.
func makeTree(k ast.Ref, v *ast.Term) *ast.Term {
	for _, v0 := range slices.Backward(k) {
		v = ast.ObjectTerm(ast.Item(v0, v))
	}
	return v
}
