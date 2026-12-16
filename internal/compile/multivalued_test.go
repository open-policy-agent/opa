// Copyright 2026 The OPA Authors
// SPDX-License-Identifier: Apache-2.0

package compile

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

func TestNormalizeMultiValuedPresence(t *testing.T) {
	for _, tc := range []struct {
		note, body, want, reject string
	}{
		{note: "array field", body: `not "a" in input.doc.tags; _ = input.doc.tags`, want: `not input.doc.tags = "a"`},
		{note: "array field, flipped", body: `not "a" in input.doc.tags; input.doc.tags = x`, want: `not input.doc.tags = "a"`},
		{note: "single field kept", body: `not input.doc.name = "a"; _ = input.doc.name`, want: `not input.doc.name = "a"; _ = input.doc.name`},
		{note: "negated, array field", body: `not _ = input.doc.tags`, reject: "input.doc.tags is an array"},
		{note: "binding used elsewhere", body: `x = input.doc.tags; x[0] = "a"`, reject: "input.doc.tags is an array"},
	} {
		t.Run(tc.note, func(t *testing.T) {
			got, errs := NormalizeMultiValued([]ast.Body{ast.MustParseBody(tc.body)}, ast.MustParseRef("input.doc"), luceneSchema)
			if tc.reject != "" {
				if len(errs) == 0 || !strings.Contains(errs[0].Error(), tc.reject) {
					t.Fatalf("expected error containing %q, got %v (%v)", tc.reject, errs, got)
				}
				return
			}
			if errs != nil {
				t.Fatal(errs)
			}
			if got[0].String() != tc.want {
				t.Errorf("expected %v, got %v", tc.want, got[0])
			}
		})
	}
}
