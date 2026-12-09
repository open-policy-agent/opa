// Copyright 2026 The OPA Authors
// SPDX-License-Identifier: Apache-2.0

package unknowns

import (
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

func TestValidate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		note    string
		unknown string
		expErr  string
	}{
		{note: "var", unknown: "x"},
		{note: "ground ref", unknown: "input.x[0].a"},
		{note: "data ref", unknown: "data.roles[_].name", expErr: "illegal unknown data.roles[_].name: refs must be ground (did you mean data.roles?)"},
		{note: "wildcard", unknown: "input.x[_]", expErr: "illegal unknown input.x[_]: refs must be ground (did you mean input.x?)"},
		{note: "var operand", unknown: "input.x[i]", expErr: "illegal unknown input.x[i]: refs must be ground (did you mean input.x?)"},
		{note: "nested ref head", unknown: "input[x.y]", expErr: "illegal unknown input[x.y]: refs must be ground (did you mean input?)"},
		{note: "call operand", unknown: "input[f(1)]", expErr: "illegal unknown input[f(1)]: refs must be ground (did you mean input?)"},
		{note: "string", unknown: `"x"`, expErr: `illegal unknown "x": expected var or ref`},
		{note: "ref not starting with var", unknown: "[1][0]", expErr: "illegal unknown [1][0]: ref must start with a variable"},
	} {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			term := ast.MustParseTerm(tc.unknown)
			err := Validate([]*ast.Term{term})
			if tc.expErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error %q, got nil", tc.expErr)
			}
			if err.Error() != tc.expErr {
				t.Fatalf("expected error %q, got %q", tc.expErr, err.Error())
			}
		})
	}
}

func TestValidateRefEmpty(t *testing.T) {
	t.Parallel()

	err := ValidateRef(ast.Ref{})
	if err == nil || err.Error() != "illegal unknown : empty ref" {
		t.Fatalf("expected empty ref error, got: %v", err)
	}
}
