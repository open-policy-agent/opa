// Copyright 2026 The OPA Authors
// SPDX-License-Identifier: Apache-2.0

// Package unknowns validates partial evaluation unknowns. It is shared by
// v1/rego (SDK backstop), v1/server (request parsing), and internal/compile
// (compile metadata annotations) so the rules stay identical across all three.
package unknowns

import (
	"fmt"

	"github.com/open-policy-agent/opa/v1/ast"
)

// Validate rejects unknowns that partial evaluation cannot honor. Only vars
// and refs reach the save set, and ref positions must be ground: a wildcard
// or variable in an unknown (input.x[_]) never matches anything there, so the
// unknown used to be silently dropped and the query evaluated as if no
// unknowns were set. Non-var/ref values went further and panicked the save
// set outright.
func Validate(unknowns []*ast.Term) error {
	for _, u := range unknowns {
		switch v := u.Value.(type) {
		case ast.Var:
		case ast.Ref:
			if err := ValidateRef(v); err != nil {
				return err
			}
		default:
			return fmt.Errorf("illegal unknown %v: expected var or ref", u)
		}
	}
	return nil
}

// ValidateRef rejects refs that the save set cannot match: empty refs, refs
// not starting with a variable, and refs with non-constant operands
// (wildcards, variables, nested refs, calls). IsGround is not enough here
// because it ignores the head of nested refs; Dynamic runs IsConstant on the
// tail and catches those.
func ValidateRef(v ast.Ref) error {
	if len(v) == 0 {
		return fmt.Errorf("illegal unknown %v: empty ref", v)
	}
	if _, ok := v[0].Value.(ast.Var); !ok {
		return fmt.Errorf("illegal unknown %v: ref must start with a variable", v)
	}
	if i := v.Dynamic(); i >= 0 {
		return fmt.Errorf("illegal unknown %v: refs must be ground (did you mean %v?)", v, v[:i])
	}
	return nil
}
