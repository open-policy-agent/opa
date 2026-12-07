// Copyright 2025 The OPA Authors
// SPDX-License-Identifier: Apache-2.0

package compile

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"

	"github.com/open-policy-agent/opa/internal/ucast"
)

type Opts struct {
	Translations map[string]any
}

// BodiesToUCAST converts the queries of a partial evaluation result to a UCAST
// tree. A nil node is no error: it means the queries impose no conditions, an
// unconditional YES. Anything that cannot be translated is an error.
func BodiesToUCAST(bs []ast.Body, opts *Opts) (*ucast.UCASTNode, error) {
	if len(bs) == 0 {
		return nil, nil
	}

	// If there's only one body, convert it directly
	if len(bs) == 1 {
		return bodyToUCAST(bs[0], opts)
	}

	// Multiple bodies are combined with OR
	nodes := make([]ucast.UCASTNode, len(bs))
	for i := range bs {
		u, err := bodyToUCAST(bs[i], opts)
		if err != nil {
			return nil, err
		}
		if u == nil { // one body holds unconditionally, so the disjunction does
			return nil, nil
		}
		nodes[i] = *u
	}
	return &ucast.UCASTNode{
		Type:  "compound",
		Op:    "or",
		Value: nodes,
	}, nil
}

func bodyToUCAST(body ast.Body, opts *Opts) (*ucast.UCASTNode, error) {
	if len(body) == 0 {
		return nil, nil
	}

	// If there's only one expression, convert it directly
	if len(body) == 1 {
		return exprToUCAST(body[0], opts)
	}

	// Multiple expressions are combined with AND
	nodes := make([]ucast.UCASTNode, len(body))
	for i, expr := range body {
		u, err := exprToUCAST(expr, opts)
		if err != nil {
			return nil, err
		}
		nodes[i] = *u
	}
	return &ucast.UCASTNode{
		Type:  "compound",
		Op:    "and",
		Value: nodes,
	}, nil
}

func exprToUCAST(expr *ast.Expr, opts *Opts) (*ucast.UCASTNode, error) {
	if expr == nil || !expr.IsCall() {
		return nil, fmt.Errorf("invalid statement %v", expr)
	}

	ref, flip, ok := refFromCall(expr)
	if !ok {
		return nil, fmt.Errorf("%v: no field operand", expr)
	}
	return callToNode(expr, ref, flip, opts)
}

// refToField drops the first part of ast.Ref, and joins the rest with "."
func refToField(r ast.Ref, opts *Opts) (string, error) {
	parts := make([]string, len(r)-1)
	for i := range len(r) - 1 {
		switch t := r[i+1].Value.(type) {
		case ast.Var:
			parts[i] = string(t)
		case ast.String:
			parts[i] = string(t)
		default:
			return "", fmt.Errorf("unexpected type in ref %v: %T (%[2]v)", r, t)
		}
	}
	return translateField(strings.Join(parts, "."), opts.Translations), nil
}

func toFieldNode(op string, r ast.Ref, v ast.Value, opts *Opts, refOK bool) (*ucast.UCASTNode, error) {
	var value any
	switch v := v.(type) {
	case ast.Ref:
		if !refOK {
			return nil, fmt.Errorf("%v: reference to field operand not supported: %v", op, v)
		}
		f, err := refToField(v, opts)
		if err != nil {
			return nil, err
		}
		value = ucast.FieldRef{
			Field: f,
		}
	case ast.Var:
		if op == ast.Equality.Name { // _ = <unknown>
			op = "ne" // this will end up as `unknown IS NOT NULL`
		} else {
			return nil, fmt.Errorf("%v: var needs evaluation: %v", op, v)
		}
	default:
		var err error
		value, err = ast.ValueToInterface(v, nil)
		if err != nil {
			return nil, err
		}
	}

	f, err := refToField(r, opts)
	if err != nil {
		return nil, err
	}
	if value == nil {
		value = ucast.Null{}
	}
	return &ucast.UCASTNode{
		Type:  "field",
		Op:    op,
		Field: f,
		Value: value,
	}, nil
}

// mirrored maps a comparison to the one that holds with its operands swapped.
var mirrored = map[string]string{
	"lt":  "gt",
	"lte": "gte",
	"gt":  "lt",
	"gte": "lte",
}

// callToNode converts a call expression to a UCASTNode, and flips the arguments
// and the comparison operator if needed.
func callToNode(e *ast.Expr, f ast.Ref, flip bool, opts *Opts) (*ucast.UCASTNode, error) {
	ref := e.OperatorTerm().Value.(ast.Ref)
	op := ref.String()

	refOK := false
	switch op {
	case ast.NotEqual.Name:
		refOK = true
		op = "ne"
	case ast.Equality.Name,
		ast.LessThan.Name,
		ast.LessThanEq.Name,
		ast.GreaterThan.Name,
		ast.GreaterThanEq.Name:
		refOK = true
	case ast.StartsWith.Name,
		ast.EndsWith.Name,
		ast.Contains.Name:
	case ast.Member.Name:
		op = "in"
	case luceneOutside.String():
		op = "outside"
	case ast.AnyPrefixMatch.Name:
		op = "startswith"
	case ast.AnySuffixMatch.Name:
		op = "endswith"
	default:
		return nil, fmt.Errorf("unsupported builtin %v", op)
	}

	i := 1
	if flip {
		i = 0
		op = cmp.Or(mirrored[op], op) // optionally replace operator
	}

	fn, err := toFieldNode(op, f, e.Operand(i).Value, opts, refOK)
	if err != nil {
		return nil, err
	}
	if !e.Negated {
		return fn, nil
	}

	return &ucast.UCASTNode{
		Type:  "compound",
		Op:    "not",
		Value: []ucast.UCASTNode{*fn},
	}, nil
}

func refFromCall(e *ast.Expr) (ast.Ref, bool, bool) {
	leftRef, ok := e.Operand(0).Value.(ast.Ref)
	if ok { // lhs is unknown
		return leftRef, false, true
	}
	rightRef, ok := e.Operand(1).Value.(ast.Ref)
	return rightRef, true, ok // rhs is unknown
}

func translateField(field string, translations map[string]any) string {
	var outTable, outColumn string
	if translations == nil {
		return field
	}
	before, after, found := strings.Cut(field, ".")
	outTable = before
	outColumn = after
	if tableMapping := translations[before]; tableMapping != nil {
		if tableMapping, ok := tableMapping.(map[string]any); ok {
			// See if there's a $table ref for the short unknown, and remap.
			if tableName, ok := tableMapping["$table"].(string); ok {
				outTable = tableName
				// swap, make believe we picked up '<outTable>.name', not 'name'
				before, after, found = outTable, before, true
				outColumn = after
			}
		}
	}
	// Is there a translation available for the table name?
	if tableMapping, ok := translations[before]; ok {
		if tableMapping, ok := tableMapping.(map[string]any); ok {
			// See if there's a mapping for the table name, and remap.
			if tableName, ok := tableMapping["$self"].(string); ok {
				outTable = tableName
			}
			// If we have a column name, try remapping it.
			if found {
				if columnName, ok := tableMapping[after].(string); ok {
					outColumn = columnName
				}
			}
		}
	}
	if found {
		return outTable + "." + outColumn
	}
	return outTable
}
