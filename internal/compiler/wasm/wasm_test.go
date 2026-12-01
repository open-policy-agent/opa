// Copyright 2018 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package wasm

import (
	"bytes"
	"testing"

	"github.com/open-policy-agent/opa/internal/planner"
	"github.com/open-policy-agent/opa/internal/wasm/instruction"
	"github.com/open-policy-agent/opa/internal/wasm/module"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/ir"
)

func TestCompilerHelloWorld(t *testing.T) {

	policy, err := planner.New().
		WithQueries([]planner.QuerySet{
			{
				Name:    "test",
				Queries: []ast.Body{ast.MustParseBody(`input.foo = 1`)},
			},
		}).Plan()

	if err != nil {
		t.Fatal(err)
	}

	c := New().WithPolicy(policy)
	_, err = c.Compile()
	if err != nil {
		t.Fatal(err)
	}
}

func TestFileAddrWithoutFiles(t *testing.T) {
	c := &Compiler{policy: &ir.Policy{Static: &ir.Static{}}}
	var buf bytes.Buffer
	c.writeFileAddrs(&buf)

	if !bytes.Equal(buf.Bytes(), []byte{0}) {
		t.Fatalf("expected an empty null-terminated filename, got %v", buf.Bytes())
	}

	for _, index := range []int{-1, 0, 1} {
		if got := c.fileAddr(index); got != c.stringOffset {
			t.Errorf("fileAddr(%d): expected %d, got %d", index, c.stringOffset, got)
		}
	}
}

func TestCompilerBadDataSegment(t *testing.T) {

	result, err := getLowestFreeDataSegmentOffset(&module.Module{})
	if err != nil || result != 0 {
		t.Fatal("expected zero but got:", result, "err:", err)
	}

	_, err = getLowestFreeDataSegmentOffset(&module.Module{Data: module.DataSection{
		Segments: []module.DataSegment{
			{
				Offset: module.Expr{
					Instrs: []instruction.Instruction{},
				},
			},
		},
	}})
	if err == nil || err.Error() != "bad data segment offset instructions" {
		t.Fatal("unexpected err:", err)
	}

	_, err = getLowestFreeDataSegmentOffset(&module.Module{Data: module.DataSection{
		Segments: []module.DataSegment{
			{
				Offset: module.Expr{
					Instrs: []instruction.Instruction{
						instruction.I64Const{Value: 100},
					},
				},
			},
		},
	}})
	if err == nil || err.Error() != "bad data segment offset expr" {
		t.Fatal("unexpected err:", err)
	}

	result, err = getLowestFreeDataSegmentOffset(&module.Module{Data: module.DataSection{
		Segments: []module.DataSegment{
			{
				Init: []byte("foo"),
				Offset: module.Expr{
					Instrs: []instruction.Instruction{
						instruction.I32Const{Value: 106},
					},
				},
			},
			{
				Init: []byte("bar"),
				Offset: module.Expr{
					Instrs: []instruction.Instruction{
						instruction.I32Const{Value: 100},
					},
				},
			},
		},
	}})
	if err != nil || result != 109 {
		t.Fatal("expected 106 but got:", result, "err:", err)
	}
}

func TestIsWasmEnabled(t *testing.T) {
	for _, bi := range []*ast.Builtin{ast.Equality, ast.Assign} {
		if !IsWasmEnabled(bi.Name) {
			t.Errorf("expected %q to be wasm enabled", bi.Name)
		}
	}
	if IsWasmEnabled(ast.HTTPSend.Name) {
		t.Errorf("expected %q not to be wasm enabled", ast.HTTPSend.Name)
	}
}
