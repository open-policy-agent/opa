// Copyright 2025 The OPA Authors
// SPDX-License-Identifier: Apache-2.0

package compile

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/open-policy-agent/opa/internal/levenshtein"
	"github.com/open-policy-agent/opa/internal/ucast"
	"github.com/open-policy-agent/opa/internal/unknowns"
	"github.com/open-policy-agent/opa/v1/ast"
)

const (
	invalidUnknownCode = "invalid_unknown"
)

type UCASTNode struct {
	internal *ucast.UCASTNode
}

func (u *UCASTNode) Map() map[string]any {
	if u.internal == nil { // unconditional YES
		return map[string]any{}
	}

	// TODO(sr): find a better way
	ret := map[string]any{}
	bs, err := json.Marshal(u.internal)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(bs, &ret); err != nil {
		panic(err)
	}
	return ret
}

func QueriesToUCAST(queries []ast.Body, mappings map[string]any) (*UCASTNode, error) {
	node, err := BodiesToUCAST(queries, &Opts{Translations: mappings})
	if err != nil {
		return nil, err
	}
	return &UCASTNode{internal: node}, nil
}

// QueriesToSQL renders the queries as a SQL WHERE clause. An unconditional YES
// is an empty string, meaning the query runs without a WHERE clause.
func QueriesToSQL(queries []ast.Body, mappings map[string]any, dialect string) (string, error) {
	node, err := BodiesToUCAST(queries, &Opts{Translations: mappings})
	if err != nil {
		return "", err
	}
	if node == nil { // unconditional YES
		return "", nil
	}
	return node.AsSQL(dialect)
}

// QueriesToLucene renders the queries as a Lucene query string. An
// unconditional YES is "*:*", as an empty query isn't valid Lucene.
func QueriesToLucene(queries []ast.Body, mappings map[string]any) (string, error) {
	node, err := BodiesToUCAST(queries, &Opts{Translations: mappings})
	if err != nil {
		return "", err
	}
	if node == nil {
		return ucast.LuceneMatchAll, nil
	}
	return node.AsLucene()
}

func ExtractUnknownsFromAnnotations(comp *ast.Compiler, ref ast.Ref) ([]ast.Ref, []*ast.Error) {
	// find ast.Rule for ref
	rules := comp.GetRulesExact(ref)
	if len(rules) == 0 {
		return nil, nil
	}
	rule := rules[0] // rule scope doesn't make sense here, so it doesn't matter which rule we use
	return unknownsFromAnnotationsSet(comp.GetAnnotationSet(), rule)
}

func unknownsFromAnnotationsSet(as *ast.AnnotationSet, rule *ast.Rule) ([]ast.Ref, []*ast.Error) {
	if as == nil {
		return nil, nil
	}
	var unknownRefs []ast.Ref
	var errs []*ast.Error

	for _, ar := range as.Chain(rule) {
		ann := ar.Annotations
		if ann == nil || ann.Compile == nil {
			continue
		}
		unkArray := ann.Compile.Unknowns
		for _, ref := range unkArray {
			if !ref.HasPrefix(ast.DefaultRootRef) && !ref.HasPrefix(ast.InputRootRef) {
				errs = append(errs, ast.NewError(invalidUnknownCode, ann.Loc(), "unknowns must be prefixed with `input` or `data`: %v", ref))
				continue
			}
			if err := unknowns.ValidateRef(ref); err != nil {
				errs = append(errs, ast.NewError(invalidUnknownCode, ann.Loc(), "%v", err))
				continue
			}
			unknownRefs = append(unknownRefs, ref)
		}
	}

	return unknownRefs, errs
}

// ExtractSchemaFromAnnotations returns the JSON Schema of the document doc that the
// inline schema annotations in scope of the rule ref declare, for doc, a reference
// containing it, or its fields. As for the type checker, the closest annotation wins.
func ExtractSchemaFromAnnotations(comp *ast.Compiler, ref, doc ast.Ref) any {
	rules := comp.GetRulesExact(ref)
	if len(rules) == 0 || comp.GetAnnotationSet() == nil {
		return nil
	}
	chain := comp.GetAnnotationSet().Chain(rules[0])
	var schema any
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Annotations == nil {
			continue
		}
		for _, sa := range chain[i].Annotations.Schemas {
			switch {
			case sa.Definition == nil:
			case doc.HasPrefix(sa.Path):
				if s := schemaAt(*sa.Definition, doc[len(sa.Path):]); s != nil {
					schema = s
				}
			case sa.Path.HasPrefix(doc):
				schema = withSchemaAt(schema, sa.Path[len(doc):], *sa.Definition)
			}
		}
	}
	return schema
}

// schemaAt is the schema of the property at path in schema, if it declares one.
func schemaAt(schema any, path ast.Ref) any {
	for _, t := range path {
		key, ok := t.Value.(ast.String)
		obj, _ := schema.(map[string]any)
		props, _ := obj["properties"].(map[string]any)
		if !ok || props == nil {
			return nil
		}
		schema = props[string(key)]
	}
	return schema
}

// withSchemaAt is schema with the property at path declared as def, leaving schema
// itself unchanged.
func withSchemaAt(schema any, path ast.Ref, def any) any {
	if len(path) == 0 {
		return def
	}
	key, ok := path[0].Value.(ast.String)
	if !ok {
		return schema
	}
	obj := map[string]any{"type": "object"}
	if o, ok := schema.(map[string]any); ok {
		maps.Copy(obj, o)
	}
	props := map[string]any{}
	if p, ok := obj["properties"].(map[string]any); ok {
		maps.Copy(props, p)
	}
	props[string(key)] = withSchemaAt(props[string(key)], path[1:], def)
	obj["properties"] = props
	return obj
}

func ExtractMaskRuleRefFromAnnotations(comp *ast.Compiler, ref ast.Ref) (ast.Ref, *ast.Error) {
	// find ast.Rule for ref
	rules := comp.GetRulesExact(ref)
	if len(rules) == 0 {
		return nil, nil
	}
	rule := rules[0] // rule scope doesn't make sense here, so it doesn't matter which rule we use
	return maskRuleFromAnnotationsSet(comp.GetAnnotationSet(), rule)
}

func maskRuleFromAnnotationsSet(as *ast.AnnotationSet, rule *ast.Rule) (ast.Ref, *ast.Error) {
	if as == nil {
		return nil, nil
	}

	for _, ar := range as.Chain(rule) {
		ann := ar.Annotations
		if ann == nil || ann.Compile == nil {
			continue
		}
		if maskRule := ann.Compile.MaskRule; maskRule != nil {
			if !maskRule.HasPrefix(ast.DefaultRootRef) {
				// If the mask_rule is not a data ref, add package prefix.
				maskRule = rule.Module.Package.Path.Extend(maskRule)
			}
			return maskRule, nil
		}
	}

	return nil, nil // No mask rule found.
}

func ShortsFromMappings(mappings map[string]any) Set[string] {
	shorts := NewSet[string]()
	for _, mapping := range mappings {
		m, ok := mapping.(map[string]any)
		if !ok {
			continue
		}
		for n, nmap := range m {
			m, ok := nmap.(map[string]any)
			if !ok {
				continue
			}
			if _, ok := m["$table"]; ok {
				shorts = shorts.Add(n)
			}
		}
	}
	return shorts
}

// Returns a list of similar rule names that might match the input string.
// Warning(philip): This is expensive, as the cost grows linearly with the
// number of rules present on the compiler. It should be used only for
// error messages.
func FuzzyRuleNameMatchHint(comp *ast.Compiler, input string) string {
	rules := comp.GetRules(ast.DefaultRootRef)
	ruleNames := make([]string, 0, len(rules))
	for _, rule := range rules {
		if rule.Default {
			continue
		}
		ruleNames = append(ruleNames, rule.Module.Package.Path.String()+"."+rule.Head.Name.String())
	}
	closest := levenshtein.ClosestStrings(65536, input, slices.Values(ruleNames))
	proposals := slices.Compact(closest)

	var msg string
	switch len(proposals) {
	case 0:
		return ""
	case 1:
		msg = fmt.Sprintf("%s undefined, did you mean %s?", input, proposals[0])
	default:
		msg = fmt.Sprintf("%s undefined, did you mean one of %v?", input, proposals)
	}
	return msg
}
