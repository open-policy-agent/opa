// Copyright 2021 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package refactor implements different refactoring operations over Rego modules.
package refactor

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/open-policy-agent/opa/v1/ast"
)

// Error defines the structure of errors returned by refactor.
type Error struct {
	Message  string        `json:"message"`
	Location *ast.Location `json:"location,omitempty"`
}

func (e Error) Error() string {

	if e.Location != nil {
		return e.Location.Format(e.Message)
	}

	return e.Message
}

// Refactor implements different refactoring operations over Rego modules eg. renaming packages.
type Refactor struct {
}

// New returns a new Refactor object.
func New() *Refactor {
	return &Refactor{}
}

// MoveQuery holds the set of Rego modules whose package paths and other references are to be rewritten
// as per the mapping defined in SrcDstMapping.
// If validate is true, the moved modules will be compiled to ensure they are valid.
type MoveQuery struct {
	Modules       map[string]*ast.Module
	SrcDstMapping map[string]string
	validate      bool
}

// WithValidation controls whether to compile moved modules to ensure they are valid.
func (mq MoveQuery) WithValidation(v bool) MoveQuery {
	mq.validate = v
	return mq
}

// MoveQueryResult defines the output of a move query and holds the rewritten modules with updated packages paths
// and references.
type MoveQueryResult struct {
	Result map[string]*ast.Module `json:"result"`
}

// validate validates moved modules by compiling them.
func (mqr *MoveQueryResult) validate() error {
	compiler := ast.NewCompiler()
	compiler.Compile(mqr.Result)

	if compiler.Failed() {
		return compiler.Errors
	}
	return nil
}

type refMapping struct {
	rawSrc string
	src    ast.Ref
	dst    ast.Ref
}

// Move rewrites Rego code by updating package paths and other references in q's modules as per
// the mapping specified in q.
func (*Refactor) Move(q MoveQuery) (*MoveQueryResult, error) {
	mappings := make([]refMapping, 0, len(q.SrcDstMapping))
	for k, v := range q.SrcDstMapping {
		src, err := ast.ParseRef(k)
		if err != nil {
			return nil, Error{Message: err.Error()}
		}
		dst, err := ast.ParseRef(v)
		if err != nil {
			return nil, Error{Message: err.Error()}
		}
		mappings = append(mappings, refMapping{rawSrc: k, src: src, dst: dst})
	}
	slices.SortFunc(mappings, func(a, b refMapping) int {
		if c := cmp.Compare(len(b.src), len(a.src)); c != 0 {
			return c
		}
		if c := a.src.Compare(b.src); c != 0 {
			return c
		}
		return cmp.Compare(a.rawSrc, b.rawSrc)
	})

	for _, name := range slices.Sorted(maps.Keys(q.Modules)) {
		module := q.Modules[name]
		pkgPath, err := movePackage(module, mappings)
		if err != nil {
			return nil, err
		}
		t := ast.NewGenericTransformer(func(x any) (any, error) {
			if s, ok := x.(ast.Ref); ok {
				for _, m := range mappings {
					if s.HasPrefix(m.src) {
						return m.dst.Concat(s[len(m.src):]), nil
					}

					// check if a reference in the policy is a prefix of a source reference
					// example: policy_reference = data.foo
					//          mapping: {"data.foo.bar": "data.baz"}
					// In this scenario, we can relocate data.foo.bar but everything under data.foo
					// (e.g., data.foo.baz, data.foo.qux, etc.) can't be relocated
					r := s.ConstantPrefix()
					if len(r) != 0 && m.src.HasPrefix(r) {
						msg := fmt.Sprintf("cannot rewrite `%v`: constant prefix `%v` of `%v` is too short", s, r, s)
						x := Error{Message: msg, Location: s[len(s)-1].Loc()}
						return nil, x
					}
				}
			}
			return x, nil
		})
		// The package path is not transformed with the rest of the module: it
		// says where the rules live rather than reading a document, so the
		// prefix check above does not apply to it. movePackage handles it.
		for _, x := range moduleBody(module) {
			if _, err := ast.Transform(t, x); err != nil {
				switch err.(type) {
				case Error:
					return nil, err
				default:
					return nil, Error{Message: err.Error()}
				}
			}
		}
		module.Package.Path = pkgPath
	}

	result := &MoveQueryResult{Result: q.Modules}

	if q.validate {
		if err := result.validate(); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// movePackage returns the package path of module after the move. A package
// that is a strict prefix of a source can stay where it is, unless one of its
// rules defines a document that overlaps the source: moving the source would
// leave that rule behind.
func movePackage(module *ast.Module, mappings []refMapping) (ast.Ref, error) {
	path := module.Package.Path
	for _, m := range mappings {
		if path.HasPrefix(m.src) {
			return m.dst.Concat(path[len(m.src):]), nil
		}
		if !m.src.HasPrefix(path) {
			continue
		}
		for _, rule := range module.Rules {
			ref := path.Extend(rule.Head.Ref())
			if ref.HasPrefix(m.src) || m.src.HasPrefix(ref.ConstantPrefix()) {
				msg := fmt.Sprintf("cannot rewrite `%v`: rule `%v` defines documents under `%v`", ref, rule.Head.Ref(), m.src)
				return nil, Error{Message: msg, Location: rule.Location}
			}
		}
	}
	return path, nil
}

func moduleBody(module *ast.Module) []any {
	body := make([]any, 0, len(module.Imports)+len(module.Rules)+len(module.Annotations))
	for _, imp := range module.Imports {
		body = append(body, imp)
	}
	for _, rule := range module.Rules {
		body = append(body, rule)
	}
	for _, a := range module.Annotations {
		body = append(body, a)
	}
	return body
}
