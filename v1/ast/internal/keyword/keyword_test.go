// Copyright 2026 The OPA Authors. All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package keyword_test

import (
	"slices"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast/internal/keyword"
)

func TestNames(t *testing.T) {
	t.Parallel()

	if got := keyword.Bits(0).Names(); !slices.Equal(got, nil) {
		t.Errorf("unexpected keyword strings: %v", got)
	}

	exp := []string{"package"}
	if got := keyword.Package.Names(); !slices.Equal(got, exp) {
		t.Errorf("unexpected keyword strings: %v", got)
	}

	exp = []string{"and", "contains", "every", "if", "in", "not", "or"}
	if got := keyword.FutureBits.Names(); !slices.Equal(got, exp) {
		t.Errorf("unexpected keyword strings: %v", got)
	}
}

func TestNamedNoAllocations(t *testing.T) {
	st := "package"
	bs := []byte(st)

	allocs := testing.AllocsPerRun(10, func() {
		_ = keyword.Named(st)
		_ = keyword.Named(bs)
	})

	if allocs > 0 {
		t.Fatalf("expected 0 allocations, got %v", allocs)
	}
}
