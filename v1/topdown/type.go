// Copyright 2022 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"github.com/open-policy-agent/opa/v1/ast"
)

func builtinIs[T ast.Value](_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	return iter(ast.InternedTerm(ast.TermValueIs[T](operands[0])))
}

func init() {
	RegisterBuiltinFunc(ast.IsNumber.Name, builtinIs[ast.Numeric])
	RegisterBuiltinFunc(ast.IsString.Name, builtinIs[ast.String])
	RegisterBuiltinFunc(ast.IsBoolean.Name, builtinIs[ast.Boolean])
	RegisterBuiltinFunc(ast.IsArray.Name, builtinIs[*ast.Array])
	RegisterBuiltinFunc(ast.IsSet.Name, builtinIs[ast.Set])
	RegisterBuiltinFunc(ast.IsObject.Name, builtinIs[ast.Object])
	RegisterBuiltinFunc(ast.IsNull.Name, builtinIs[ast.Null])
}
