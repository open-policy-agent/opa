// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type testResolver struct {
	input       *Term
	data        *Term
	failRef     Ref
	unknownRefs Set
	args        []Value
}

func (r testResolver) Resolve(ref Ref) (Value, error) {
	if ref[0].Equal(FunctionArgRootDocument) {
		if v, ok := ref[1].Value.(Number); ok {
			if i, ok := v.Int(); ok && 0 <= i && i < len(r.args) {
				return r.args[i], nil
			}
		}
	}
	if r.unknownRefs != nil && r.unknownRefs.Contains(NewTerm(ref)) {
		return nil, UnknownValueErr{}
	}
	if ref.Equal(r.failRef) {
		return nil, errors.New("some error")
	}
	if ref.HasPrefix(InputRootRef) {
		v, err := r.input.Value.Find(ref[1:])
		if err != nil {
			return nil, nil
		}
		return v, nil
	}
	if r.data != nil && ref.HasPrefix(DefaultRootRef) {
		v, err := r.data.Value.Find(ref[1:])
		if err != nil {
			return nil, nil
		}
		return v, nil
	}
	panic("illegal value")
}

func TestBaseDocEqIndexing(t *testing.T) {
	opts := ParserOptions{AllFutureKeywords: true}

	expectOnlyGroundRefs := func(exp bool) func(*testing.T, *IndexResult) {
		return func(t *testing.T, res *IndexResult) {
			t.Helper()
			if act := res.OnlyGroundRefs; exp != act {
				t.Errorf("OnlyGroundRefs: expected %v, got %v", exp, act)
			}
		}
	}

	everyMod := MustParseModuleWithOpts(`package test
	p if { every _ in [] { input.a = 1 } }`, opts)

	// NOTE(sr): This looks a bit silly; but it's what
	//
	//   every x in input.a { input.x == x }
	//
	// will get rewritten to -- so to assert that the domain of 'every' expressions
	// get respected in the rule indexing, we'll need to provide this "pseudo-compiled"
	// mod source here.
	everyModWithDomain := MustParseModuleWithOpts(`package test
	p if {
		__local0__ = input.a
		every x in __local0__ { input.x = x }
	} {
		input.b = 1
	}`, opts)

	// NOTE(sr): pseudo-compiled, as with everyModWithDomain above. These are what
	//
	//   p if { x := input; x.foo == "a" }
	//
	// and friends get rewritten to -- the ref ends up rooted at a local rather
	// than at input, and the indexer has to resolve that head to index at all.
	//
	// Note that `in` and glob.match never receive a ref operand directly: their
	// operands are always hoisted to a variable first, so those two benefit only
	// via the assignment that does the hoisting. The cases below are written the
	// way the compiler actually emits them.
	localHeadMod := MustParseModuleWithOpts(`package test

	whole if { __local0__ = input; __local0__.foo = "a" }
	whole if { __local1__ = input; __local1__.foo = "b" }

	intermediate if { __local2__ = input.a.b; __local2__.c = "a" }
	intermediate if { __local3__ = input.a.b; __local3__.c = "b" }

	member if { __local4__ = input; __local5__ = __local4__.foo; "a" in __local5__ }
	member if { __local6__ = input; __local7__ = __local6__.foo; "b" in __local7__ }

	globmatch if { __local8__ = input; __local9__ = __local8__.foo; glob.match("a/*", ["/"], __local9__) }
	globmatch if { __local10__ = input; __local11__ = __local10__.foo; glob.match("b/*", ["/"], __local11__) }

	# The head resolves to a composite rather than a ref, so there is nothing to
	# index and both rules have to be evaluated.
	unresolvable if { __local12__ = [1, 2, 3]; __local12__[0] = 1 }
	unresolvable if { __local13__ = [1, 2, 3]; __local13__[0] = 2 }

	# Bare refs run through the equality path, too, so their heads resolve as well.
	naked_local if { __local14__ = input; __local14__.foo }
	naked_local if { __local15__ = input; __local15__.bar }

	# The assignment __local17__ = __local16__ records "input.a = __local17__" next
	# to "input.a = __local16__", so a head reached through a chain of assignments
	# resolves just as well as one assigned the ref directly.
	chained if { __local16__ = input.a; __local17__ = __local16__; __local17__.b = "a" }
	chained if { __local18__ = input.a; __local19__ = __local18__; __local19__.b = "b" }

	# Nothing sets input apart from data here.
	from_data if { __local20__ = data.roles; __local20__.a = 1 }
	from_data if { __local21__ = data.roles; __local21__.a = 2 }

	# The ref spliced onto the resolved head is subject to the same conditions as one
	# written out: a single trailing variable is fine, wildcard or not -- only the
	# ground prefix gets indexed, exactly as for "input.foo[_] = value" --
	trailingvar if { __local22__ = input; __local22__.foo[__local23__] = "a" }
	trailingvar if { __local24__ = input; __local24__.foo[_] = "b" }

	# but a variable anywhere else leaves nothing indexable.
	nonground if { __local25__ = input; __local25__.foo[__local26__].bar = "a" }
	nonground if { __local27__ = input; __local27__.foo[__local28__].bar = "b" }

	# The head resolves to a ref, but a virtual one, which the indexer cannot look up.
	virtual if { __local29__ = data.test.vd; __local29__.foo = "a" }
	virtual if { __local30__ = data.test.vd; __local30__.foo = "b" }`, opts)

	// The operand body of an `and`/`or` is its own scope, so the local assigned in
	// the enclosing body has to be resolved through refindices.resolvable (see
	// operandAlternatives) rather than the rule's own indices alone.
	logicalOpts := ParserOptions{
		Capabilities:   CapabilitiesForThisVersion(CapabilitiesExperimentalKeywords(true)),
		FutureKeywords: []string{"and", "or", "not"},
	}

	logicalHeadMod := MustParseModuleWithOpts(`package test

	conj if { __local0__ = input; __local0__.foo = "a" and __local0__.bar = "a" }
	conj if { __local1__ = input; __local1__.foo = "b" and __local1__.bar = "b" }

	disj if { __local2__ = input; __local2__.foo = "a" or __local2__.foo = "aa" }
	disj if { __local3__ = input; __local3__.foo = "b" or __local3__.foo = "bb" }`, logicalOpts)

	// NOTE(sr): pseudo-compiled once more -- this is
	//
	//   p if { x := input.role; y := x; y == "a" }
	//
	// The chain of assignments records "input.role can be anything" once per local,
	// and the concrete value from the comparison replaces only the first of them.
	chainedValueMod := MustParseModuleWithOpts(`package test

	p if { __local0__ = input.role; __local1__ = __local0__; __local1__ = "a" }
	p if { __local2__ = input.role; __local3__ = __local2__; __local3__ = "b" }`, opts)

	refMod := MustParseModuleWithOpts(`package test

	ref.single.value.ground = x if x := input.x

	ref.single.value.key[k] = v if { k := input.k; v := input.v }

	ref.multi.value.ground contains x if x := input.x

	ref.multiple.single.value.ground = x if x := input.x
	ref.multiple.single.value[y] = x if { x := input.x; y := index.y }

	# ref.multi.value.key[k] contains v if { k := input.k; v := input.v } # not supported yet
	`, opts)

	mod := module(`
	package test

	exact if {
		input.x = 1
		input.y = 2
	} {
		input.x = 3
		input.y = 4
	}


	scalars if {
		input.x = 0
		input.y = 1
	} {
		1 = input.y  # exercise ordering
		input.x = 0
	} {
		input.y = 2
		input.z = 2
	} {
		input.x = 2
	}

	vars if {
		input.x = 1
		input.y = 2
	} {
		input.x = x
		input.y = 3
	} {
		input.x = 4
		input.z = 5
	}

	composite_arr if {
		input.x = 1
		input.y = [1,2,3]
		input.z = 1
	} {
		input.x = 1
		input.y = [1,2,4,x]
	} {
		input.y = [1,2,y,5]
		input.z = 3
	} {
		input.y = []
	} {
		# Must be included in all results as nested composites are not indexed.
		input.y = [1,[2,3],4]
	}

	composite_obj if {
		input.y = {"foo": "bar", "bar": x}
	}

	equal if {
		input.x == 1
	} {
		input.x == 2
	} {
		input.y == 3
	}

	naked if {
		input.x
	} {
		input.y
	}

	# filtering ruleset contains rules that cannot be indexed (for different reasons).
	filtering if {
		count([], x)
	} {
		not input.x = 0
	} {
		x = [1,2,3]
		x[0] = 1
	} {
		input.x[_] = 1 # can be indexed since 1.14.0
	} {
		input.x[input.y] = 1
	} {
		# include one rule that can be indexed to exercise merging of root non-indexable
		# rules with other rules.
		input.x = 1
	} {
		input.foo = "bar" with data.baz as "qux"
	}

	# exercise default keyword
	default allow = false
	allow if {
		input.x = 1
	} {
		input.x = 0
	}

	glob_match if {
		x = input.x
		glob.match("foo:*:bar", [":"], x)
	} {
		x = input.x
		glob.match("foo:*:baz", [":"], x)
	} {
		x = input.x
		glob.match("foo:*:*", [":"], x)
	} {
		x = input.x
		glob.match("dead:*:beef", [":"], x)
	}

	glob_match_mappers if {
		input.x = x
		glob.match("foo:*", [":"], x)
	}

	glob_match_mappers if {
		input.x = x
	}

	glob_match_mappers_non_mapped_match if {
		input.x = "/bar"
	}

	glob_match_mappers_non_mapped_match if {
		input.x = x
		glob.match("bar", ["/"], x)
	}

	glob_match_overlapped_mappers if {
		input.x = x
		glob.match("foo:*", [":"], x)
	}

	glob_match_overlapped_mappers if {
		input.x = x
		glob.match("foo/*", ["/"], x)
	}

	glob_match_disjoint_mappers if {
		input.x = x
		glob.match("foo:*", [":"], x)
	}

	glob_match_disjoint_mappers if {
		input.x = x
		glob.match("bar/*", ["/"], x)
	}

	glob_match_escaped_value if {
		input.x = x
		glob.match("*.exe", ["/", "."], x)
	}

	glob_match_escaped_pattern if {
		input.x = x
		glob.match("*.evil\\.com", [], x)
	}

	glob_match_escaped_wildcard if {
		input.x = x
		glob.match("a.\\*", ["."], x)
	}
	`)

	// What `some x in <literal>` compiles to: the literal bound to a local, and
	// another local bound to its elements. Each ruleset's first rule ranges over
	// a and b, its second over c.
	many := make([]string, 40)
	for j := range many {
		many[j] = strconv.Quote(fmt.Sprintf("a%d", j))
	}
	literalMod := MustParseModuleWithOpts(fmt.Sprintf(`package test

	value contains 1 if { c = {"a", "b"}; r = c[k]; input.role = r }
	value contains 2 if { c = {"c"}; r = c[k]; input.role = r }

	array contains 1 if { c = ["a", "b"]; r = c[k]; input.role = r }
	array contains 2 if { c = ["c"]; r = c[k]; input.role = r }

	input_ref contains 1 if { c = {"a", "b"}; r = c[k]; input.x[r] = 1 }
	input_ref contains 2 if { c = {"c"}; r = c[k]; input.x[r] = 1 }

	data_ref contains 1 if { c = {"a", "b"}; r = c[k]; data.policy[r].on = true }
	data_ref contains 2 if { c = {"c"}; r = c[k]; data.policy[r].on = true }

	lookup contains 1 if { c = {"a", "b"}; g = c[k]; data.groups[g].members[input.subject] }
	lookup contains 2 if { c = {"c"}; g = c[k]; data.groups[g].members[input.subject] }

	alias contains 1 if { c = {"a", "b"}; g = c[k]; h = g; data.groups[h].members[input.subject] }
	alias contains 2 if { c = {"c"}; g = c[k]; h = g; data.groups[h].members[input.subject] }

	named contains 1 if { gs = {"a", "b"}; hs = gs; g = hs[k]; data.groups[g].members[input.subject] }
	named contains 2 if { gs = {"c"}; hs = gs; g = hs[k]; data.groups[g].members[input.subject] }

	two_locals contains 1 if { c = {"a", "b"}; g = c[k]; d = {"members", "admins"}; m = d[j]; data.groups[g][m][input.subject] }
	two_locals contains 2 if { c = {"c"}; g = c[k]; d = {"members", "admins"}; m = d[j]; data.groups[g][m][input.subject] }

	# Past maxIndexPaths the rule's alternatives are dropped, as for an or.
	many_paths contains 1 if { c = {%[1]s}; r = c[k]; input.role = r }
	many_paths contains 2 if { c = {"c"}; r = c[k]; input.role = r }

	# Lookups are not paths, so there is no such limit on them.
	many_lookups contains 1 if { c = {%[1]s}; g = c[k]; data.groups[g].members[input.subject] }
	many_lookups contains 2 if { c = {"c"}; g = c[k]; data.groups[g].members[input.subject] }

	non_scalar contains 1 if { c = {"a", ["b"]}; r = c[k]; input.role = r }
	non_scalar contains 2 if { c = {"c"}; r = c[k]; input.role = r }

	from_input contains 1 if { r = input.set[k]; input.role = r }
	from_input contains 2 if { r = input.set[k]; input.subject = r }

	# Keys and values iterated together are substituted in pairs: crossed,
	# rule 1 would reach users/read.
	pairs contains 1 if { c = {"users": "write", "admins": "read"}; perm = c[group]; data.groups[group].perms[perm][input.subject] }
	pairs contains 2 if { c = {"users": "read"}; perm = c[group]; data.groups[group].perms[perm][input.subject] }
	pairs contains 3 if { c = ["ops"]; g = c[i]; data.groups[g].perms.write[input.subject] }
	`, strings.Join(many, ", ")), opts)
	// What `some s in input.subjects` and `input.subjects[_]` compile to: a local
	// bound to an element of a collection.
	elementMod := MustParseModuleWithOpts(`package test

	element_eq contains 1 if { s = input.subjects[i]; s = "admin" }
	element_eq contains 2 if { s = input.subjects[i]; s = "root" }

	element_alias contains 1 if { s = input.subjects[i]; t = s; t = "admin" }
	element_alias contains 2 if { s = input.subjects[i]; t = s; t = "root" }

	element_data contains 1 if { r = data.roles.bob[i]; r = "admin" }
	element_data contains 2 if { r = data.roles.bob[i]; r = "root" }

	element_or contains 1 if { s = input.subjects[i]; {s = "admin"} or {s = "x"} }
	element_or contains 2 if { s = input.subjects[i]; {s = "root"} or {s = "y"} }

	element_values contains 1 if { v = input.obj[k]; v = "admin" }
	element_values contains 2 if { v = input.obj[k]; v = "root" }

	element_non_scalar contains 1 if { s = input.subjects[i]; s = ["admin"] }
	element_non_scalar contains 2 if { s = input.subjects[i]; s = ["root"] }

	element_lookup contains 1 if { s = input.subjects[i]; data.groups.g1.members[s] }
	element_lookup contains 2 if { s = input.subjects[i]; data.groups.g2.members[s] }

	element_lookup_or contains 1 if { s = input.subjects[i]; {data.groups.g1.members[s]} or {data.groups.g2.members[s]} }
	element_lookup_or contains 2 if { s = input.subjects[i]; data.groups.g3.members[s] }

	element_lookup_literal contains 1 if { c = {"g1", "g2"}; g = c[k]; s = input.subjects[i]; data.groups[g].members[s] }
	element_lookup_literal contains 2 if { c = {"g3"}; g = c[k]; s = input.subjects[i]; data.groups[g].members[s] }

	element_in contains 1 if { s = input.subjects[i]; s in {"admin", "ops"} }
	element_in contains 2 if { s = input.subjects[i]; s in ["root"] }

	element_in_non_scalar contains 1 if { s = input.subjects[i]; s in {"admin", ["ops"]} }
	element_in_non_scalar contains 2 if { s = input.subjects[i]; s in ["root"] }

	element_in_same_key contains 1 if { s = input.subjects[i]; s in {"admin"}; t = input.requests[i]; t in {"docs"} }
	`, opts)
	lookupKeyMod := MustParseModuleWithOpts(`package test

	number_key contains 1 if { data.roles[input.id] }
	number_key contains 2 if { input.other }
	`, opts)
	elementData := `{
		"roles": {"bob": ["admin", "dev"]},
		"groups": {"g1": {"members": {"alice": true}}, "g2": {"members": {"bob": true}}, "g3": {"members": {"carol": true}}}
	}`
	literalInput := `{"role": "c", "subject": "alice", "x": {"c": 1}, "set": ["a", "b", "c"]}`
	literalData := `{
		"policy": {"a": {"on": false}, "b": {"on": false}, "c": {"on": true}},
		"groups": {"a": {"members": {}}, "b": {"members": {}}, "c": {"members": {"alice": true}}}
	}`

	tests := []struct {
		note        string
		module      *Module
		ruleset     string
		ruleRef     Ref
		input       string
		data        string
		isVirtual   func(Ref) bool
		unknowns    []string
		args        []Value
		expectedRS  any
		expectedDR  *Rule
		checkResult func(*testing.T, *IndexResult)
	}{
		{
			note:    "exact match",
			ruleset: "exact",
			input:   `{"x": 3, "y": 4}`,
			expectedRS: []string{
				`exact if { input.x = 3; input.y = 4 }`,
			},
			checkResult: expectOnlyGroundRefs(true), // covering base case
		},
		{
			note:    "undefined match",
			ruleset: "scalars",
			input:   `{"x": 2, "y": 2}`,
			expectedRS: []string{
				`scalars if { input.x = 2 }`},
		},
		{
			note:    "disjoint match",
			ruleset: "scalars",
			input:   `{"x": 2, "y": 2, "z": 2}`,
			expectedRS: []string{
				`scalars if { input.x = 2 }`,
				`scalars if { input.y = 2; input.z = 2}`},
		},
		{
			note:    "ordering match",
			ruleset: "scalars",
			input:   `{"x": 0, "y": 1}`,
			expectedRS: []string{
				`scalars if { input.x = 0; input.y = 1 }`,
				`scalars if { 1 = input.y; input.x = 0 }`},
		},
		{
			note:    "type no match",
			ruleset: "vars",
			input:   `{"y": 3, "x": {1,2,3}}`,
			expectedRS: []string{
				`vars if { input.x = x; input.y = 3 }`,
			},
		},
		{
			note:    "var match",
			ruleset: "vars",
			input:   `{"x": 1, "y": 3}`,
			expectedRS: []string{
				`vars if { input.x = x; input.y = 3 }`,
			},
		},
		{
			note:    "var match disjoint",
			ruleset: "vars",
			input:   `{"x": 4, "z": 5, "y": 3}`,
			expectedRS: []string{
				`vars if { input.x = x; input.y = 3 }`,
				`vars if { input.x = 4; input.z = 5 }`,
			},
		},
		{
			note:    "array match",
			ruleset: "composite_arr",
			input: `{
				"x": 1,
				"y": [1,2,3],
				"z": 1,
			}`,
			expectedRS: []string{
				`composite_arr if { input.x = 1; input.y = [1,2,3]; input.z = 1 }`,
				`composite_arr if { input.y = [1,[2,3],4] }`,
			},
		},
		{
			note:    "array var match",
			ruleset: "composite_arr",
			input: `{
				"x": 1,
				"y": [1,2,4,5],
			}`,
			expectedRS: []string{
				`composite_arr if { input.x = 1; input.y = [1,2,4,x] }`,
				`composite_arr if { input.y = [1,[2,3],4] }`,
			},
		},
		{
			note:    "array var multiple match",
			ruleset: "composite_arr",
			input: `{
				"x": 1,
				"y": [1,2,4,5],
				"z": 3,
			}`,
			expectedRS: []string{
				`composite_arr if { input.x = 1; input.y = [1,2,4,x] }`,
				`composite_arr if { input.y = [1,2,y,5]; input.z = 3 }`,
				`composite_arr if { input.y = [1,[2,3],4] }`,
			},
		},
		{
			note:    "array nested match non-indexable rules",
			ruleset: "composite_arr",
			input: `{
				"x": 1,
				"y": [1,[2,3],4],
			}`,
			expectedRS: []string{
				`composite_arr if { input.y = [1,[2,3],4] }`,
			},
		},
		{
			note:    "array empty match",
			ruleset: "composite_arr",
			input:   `{"y": []}`,
			expectedRS: []string{
				`composite_arr if { input.y = [] }`,
				`composite_arr if { input.y = [1,[2,3],4] }`,
			},
		},
		{
			note:    "object match non-indexable rule",
			ruleset: "composite_obj",
			input:   `{"y": {"foo": "bar", "bar": "baz"}}`,
			expectedRS: []string{
				`composite_obj if { input.y = {"foo": "bar", "bar": x} }`,
			},
		},
		{
			note:    "match ==",
			ruleset: "equal",
			input:   `{"x": 2, "y": 3}`,
			expectedRS: []string{
				"equal if { input.y == 3 }",
				"equal if { input.x == 2 }",
			},
		},
		{
			note:       "miss ==",
			ruleset:    "equal",
			input:      `{"x": 1000, "y": 1000}`,
			expectedRS: []string{},
		},
		{
			note:    "hit both",
			ruleset: "naked",
			input:   `{"x": 1000, "y": 1000}`,
			expectedRS: []string{
				"naked if { input.y }",
				"naked if { input.x }",
			},
		},
		{
			note:    "hit one",
			ruleset: "naked",
			input:   `{"x": false}`,
			expectedRS: []string{
				"naked if { input.x }",
			},
		},
		{
			note:       "miss",
			ruleset:    "naked",
			input:      `{"z": "onk"}`,
			expectedRS: []string{},
		},
		{
			note:       "default rule only",
			ruleset:    "allow",
			input:      `{"x": 2}`,
			expectedRS: []string{},
			expectedDR: MustParseRule(`default allow = false`),
		},
		{
			note:       "match and default rule",
			ruleset:    "allow",
			input:      `{"x": 1}`,
			expectedRS: []string{"allow { input.x = 1 }"},
			expectedDR: MustParseRule(`default allow = false`),
		},
		{
			note:    "match and non-indexable rules",
			ruleset: "filtering",
			input:   `{"x": 1}`,
			expectedRS: mod.RuleSet(Var("filtering")).Diff(NewRuleSet(
				MustParseRuleWithOpts(`filtering if { input.x[_] = 1 }`, opts),
			)),
		},
		{
			note:    "non-indexable rules",
			ruleset: "filtering",
			input:   `{}`,
			expectedRS: mod.RuleSet(Var("filtering")).Diff(NewRuleSet(
				MustParseRuleWithOpts(`filtering if { input.x = 1 }`, opts),
				MustParseRuleWithOpts(`filtering if { input.x[_] = 1 }`, opts),
			)),
		},
		{
			note:       "unknown: all",
			ruleset:    "composite_arr",
			unknowns:   []string{`input.x`, `input.y`, `input.z`},
			expectedRS: mod.RuleSet(Var("composite_arr")),
		},
		{
			note:     "unknown: partial",
			ruleset:  "composite_arr",
			unknowns: []string{`input.x`, `input.y`},
			input:    `{"z": 3}`,
			expectedRS: mod.RuleSet(Var("composite_arr")).Diff(NewRuleSet(MustParseRuleWithOpts(`composite_arr if {
				input.x = 1
				input.y = [1,2,3]
				input.z = 1
			}`, opts))),
		},
		{
			note:    "glob.match",
			ruleset: "glob_match",
			input:   `{"x": "foo:1234:bar"}`,
			expectedRS: []string{`
			glob_match if {
				x = input.x
				glob.match("foo:*:bar", [":"], x)
			}`, `
			glob_match if {
				x = input.x
				glob.match("foo:*:*", [":"], x)
			}`},
		},
		{
			note:    "glob.match - mapper and no mapper",
			ruleset: "glob_match_mappers",
			input:   `{"x": "foo:bar"}`,
			expectedRS: []string{
				`
				glob_match_mappers if {
					input.x = x
					glob.match("foo:*", [":"], x)
				}
			`,
				`
				glob_match_mappers if {
					input.x = x
				}
			`},
		},
		{
			note:    "glob.match - mapper and no mapper, non-mapped value matches",
			ruleset: "glob_match_mappers_non_mapped_match",
			input:   `{"x": "/bar"}`,
			expectedRS: []string{
				`glob_match_mappers_non_mapped_match if {
					input.x = "/bar"
				}`},
		},
		{
			// NOTE(tsandall): The rule index returns both rules because the trie nodes
			// store multiple mappers and will traverse each one. Since both mappers
			// generate a trie structure of:
			//
			//		array
			//		  scalar("foo")
			//		    any
			//
			// The rules are added to the same leaf node. In the future, we could improve
			// the indexer to distinguish the trie nodes using the delimiter but until
			// then the indexer can just return extra rules.
			note:    "glob.match - multiple overlapped mappers",
			ruleset: "glob_match_overlapped_mappers",
			input:   `{"x": "foo:bar"}`,
			expectedRS: []string{
				`
				glob_match_overlapped_mappers if {
					input.x = x
					glob.match("foo:*", [":"], x)
				}
				`, `
				glob_match_overlapped_mappers if {
					input.x = x
					glob.match("foo/*", ["/"], x)
				}
				`,
			},
		},
		{
			note:    "glob.match - multiple disjoint mappers",
			ruleset: "glob_match_disjoint_mappers",
			input:   `{"x": "foo:bar"}`,
			expectedRS: []string{
				`glob_match_disjoint_mappers if { input.x = x; glob.match("foo:*", [":"], x) }`,
			},
		},
		{
			note:       "glob.match unexpected value type",
			ruleset:    "glob_match",
			input:      `{"x": [0]}`,
			expectedRS: []string{},
		},
		{
			// A backslash in the value escapes nothing: "setup\.exe" splits
			// into ["setup\", "exe"], and the rule matches.
			note:    "glob.match - value with an escaped delimiter",
			ruleset: "glob_match_escaped_value",
			input:   `{"x": "setup\\.exe"}`,
			expectedRS: []string{
				`glob_match_escaped_value if { input.x = x; glob.match("*.exe", ["/", "."], x) }`,
			},
		},
		{
			note:       "glob.match - value with a backslash, no match",
			ruleset:    "glob_match_escaped_value",
			input:      `{"x": "setup\\.png"}`,
			expectedRS: []string{},
		},
		{
			// The escaped delimiter hides a segment boundary the value split cannot
			// see, so the pattern is not used for indexing and the rule is always returned.
			note:    "glob.match - pattern with an escaped delimiter",
			ruleset: "glob_match_escaped_pattern",
			input:   `{"x": "www.evil.com"}`,
			expectedRS: []string{
				`glob_match_escaped_pattern if { input.x = x; glob.match("*.evil\\.com", [], x) }`,
			},
		},
		{
			note:    "glob.match - pattern with an escaped wildcard",
			ruleset: "glob_match_escaped_wildcard",
			input:   `{"x": "a.*"}`,
			expectedRS: []string{
				`glob_match_escaped_wildcard if { input.x = x; glob.match("a.\\*", ["."], x) }`,
			},
		},
		{
			note: "glob.match: do not index captured output",
			module: module(`package test
				p if { x = input.x; glob.match("/a/*/c", ["/"], x, false) }
			`),
			ruleset: "p",
			input:   `{"x": "wrong"}`,
			expectedRS: []string{
				`p if { x = input.x; glob.match("/a/*/c", ["/"], x, false) }`,
			},
		},
		{
			note: "functions: args match",
			module: module(`package test
			f(x) = y if {
				input.a = "foo"
				x = 10
				y := 10
			}
			f(x) = 12 if { x = 11 }
			f(x) = x+1 if {
				input.a = x
				x != 10
				x != 11
			}`),
			ruleset: "f",
			input:   `{"a": "foo"}`,
			args:    []Value{Number("11")},
			expectedRS: []string{
				`f(x) = 12 if { x = 11 } `,
				`f(x) = plus(x, 1) if { input.a = x; neq(x, 10); neq(x, 11) }`, // neq not respected in index
			},
		},
		{
			note: "functions: input + args match",
			module: module(`package test
			f(x) = y if {
				input.a = "foo"
				x = 10
				y := 10
			}
			f(x) = 12 if { x = 11 }
			f(x) = x+1 if {
				input.a = x
				x != 10
				x != 11
			}`),
			ruleset: "f",
			input:   `{"a": "foo"}`,
			args:    []Value{Number("10")},
			expectedRS: []string{
				`f(x) = y if { input.a = "foo"; x = 10; assign(y, 10) }`,
				`f(x) = plus(x, 1) if { input.a = x; neq(x, 10); neq(x, 11) }`, // neq not respected in index
			},
		},
		{
			note: "functions: multiple args, each matches",
			module: module(`package test
			g(x, y) = z if {
				x = 12
				y = "monkeys"
				z = 1
			}
			g(a, b) = c if {
				a = "a"
				b = "b"
				c = "c"
			}`),
			ruleset: "g",
			args:    []Value{Number("12"), StringTerm("monkeys").Value},
			expectedRS: []string{
				`g(x, y) = z if { x = 12; y = "monkeys"; z = 1 }`,
			},
		},
		{
			note: "functions: glob.match in function, arg matching first glob",
			module: module(`package test
			glob_f(a) = true if {
				glob.match("foo:*", [":"], a)
			}
			glob_f(a) = true if {
				glob.match("baz:*", [":"], a)
			}
			glob_f(a) = true if {
				a = 12
			}`),
			ruleset: "glob_f",
			args:    []Value{StringTerm("foo:bar").Value},
			expectedRS: []string{
				`glob_f(a) = true if { glob.match("foo:*", [":"], a) }`,
			},
		},
		{
			note: "functions: glob.match in function, arg matching second glob",
			module: module(`package test
			glob_f(a) = true if {
				glob.match("foo:*", [":"], a)
			}
			glob_f(a) = true if {
				glob.match("baz:*", [":"], a)
			}
			glob_f(a) = true if {
				a = 12
			}`),
			ruleset: "glob_f",
			args:    []Value{StringTerm("baz:bar").Value},
			expectedRS: []string{
				`glob_f(a) = true if { glob.match("baz:*", [":"], a) }`,
			},
		},
		{
			note: "functions: glob.match in function, arg matching non-glob rule",
			module: module(`package test
			glob_f(a) = true if {
				glob.match("baz:*", [":"], a)
			}
			glob_f(a) = true if {
				a = 12
			}`),
			ruleset: "glob_f",
			args:    []Value{Number("12")},
			expectedRS: []string{
				`glob_f(a) = true if { a = 12 }`,
			},
		},
		{
			note: "functions: multiple outputs for same inputs",
			module: module(`package test
			f(x) = y if { a = x; equal(a, 1, r); y = r }
			f(x) = y if { a = x; equal(a, 2, r); y = r }`),
			ruleset: "f",
			input:   `{}`,
			args:    []Value{Number("1")},
			expectedRS: []string{
				`f(x) = y if { a = x; equal(a, 1, r); y = r }`,
				`f(x) = y if { a = x; equal(a, 2, r); y = r }`,
			},
		},
		{
			note: "functions: do not index equal(x,y,z)",
			module: module(`package test
				f(x) = y if { equal(x, 1, z); y = z }
			`),
			ruleset: "f",
			input:   `{}`,
			args:    []Value{Number("2")},
			expectedRS: []string{
				`f(x) = y if { equal(x, 1, z); y = z }`,
			},
		},
		{
			note:       "every: do not index body",
			module:     everyMod,
			ruleset:    "p",
			input:      `{"a": 2}`,
			expectedRS: RuleSet(everyMod.Rules),
		},
		{
			note:       "every: index domain",
			module:     everyModWithDomain,
			ruleset:    "p",
			input:      `{"a": [1]}`,
			expectedRS: RuleSet([]*Rule{everyModWithDomain.Rules[0]}),
		},
		{
			note:       "local ref head: whole input document",
			module:     localHeadMod,
			ruleset:    "whole",
			input:      `{"foo": "a"}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[0]}),
		},
		{
			note:       "local ref head: inside an `and` operand",
			module:     logicalHeadMod,
			ruleset:    "conj",
			input:      `{"foo": "a", "bar": "a"}`,
			expectedRS: RuleSet([]*Rule{logicalHeadMod.Rules[0]}),
		},
		{
			note:       "local ref head: inside an `or` operand",
			module:     logicalHeadMod,
			ruleset:    "disj",
			input:      `{"foo": "aa"}`,
			expectedRS: RuleSet([]*Rule{logicalHeadMod.Rules[2]}),
		},
		{
			note:       "local ref head: intermediate ref",
			module:     localHeadMod,
			ruleset:    "intermediate",
			input:      `{"a": {"b": {"c": "a"}}}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[2]}),
		},
		{
			note:       "local ref head: membership, via the hoisting assignment",
			module:     localHeadMod,
			ruleset:    "member",
			input:      `{"foo": ["a"]}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[4]}),
		},
		{
			note:       "local ref head: glob.match, via the hoisting assignment",
			module:     localHeadMod,
			ruleset:    "globmatch",
			input:      `{"foo": "a/b"}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[6]}),
		},
		{
			note:       "local ref head: unresolvable head is not indexed",
			module:     localHeadMod,
			ruleset:    "unresolvable",
			input:      `{}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[8], localHeadMod.Rules[9]}),
		},
		{
			note:       "local ref head: bare ref",
			module:     localHeadMod,
			ruleset:    "naked_local",
			input:      `{"foo": true}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[10]}),
		},
		{
			note:       "local ref head: chain of assignments",
			module:     localHeadMod,
			ruleset:    "chained",
			input:      `{"a": {"b": "a"}}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[12]}),
		},
		{
			note:       "local ref head: rooted at data",
			module:     localHeadMod,
			ruleset:    "from_data",
			data:       `{"roles": {"a": 1}}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[14]}),
		},
		{
			note:       "local ref head: trailing variable, ground prefix is indexed",
			module:     localHeadMod,
			ruleset:    "trailingvar",
			input:      `{"foo": ["a"]}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[16]}),
		},
		{
			note:       "local ref head: non-ground remainder is not indexed",
			module:     localHeadMod,
			ruleset:    "nonground",
			input:      `{"foo": [{"bar": "a"}]}`,
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[18], localHeadMod.Rules[19]}),
		},
		{
			note:       "local ref head: virtual document is not indexed",
			module:     localHeadMod,
			ruleset:    "virtual",
			isVirtual:  func(ref Ref) bool { return ref.HasPrefix(MustParseRef("data.test.vd")) },
			expectedRS: RuleSet([]*Rule{localHeadMod.Rules[20], localHeadMod.Rules[21]}),
		},
		{
			note:       "chained assignment: concrete value supersedes the leftover any-entry",
			module:     chainedValueMod,
			ruleset:    "p",
			input:      `{"role": "a"}`,
			expectedRS: RuleSet([]*Rule{chainedValueMod.Rules[0]}),
		},
		{
			// Deliberate: resolveVarToRef maps a formal to an `args[i]` ref, which
			// isValidIndexRef rejects -- indexing bare formals works by bypassing that
			// validation, and sub-paths of args would need the resolver to know about them.
			note: "local ref head: function argument is not indexed",
			module: module(`package test
			f(x) = 1 if { x.foo = "a" }
			f(x) = 2 if { x.foo = "b" }`),
			ruleset: "f",
			args:    []Value{MustParseTerm(`{"foo": "a"}`).Value},
			expectedRS: []string{
				`f(x) = 1 if { x.foo = "a" }`,
				`f(x) = 2 if { x.foo = "b" }`,
			},
		},
		{
			note:        "ref: single value, ground ref",
			module:      refMod,
			ruleRef:     MustParseRef("ref.single.value.ground"),
			input:       `{"x": 1}`,
			expectedRS:  RuleSet([]*Rule{refMod.Rules[0]}),
			checkResult: expectOnlyGroundRefs(true),
		},
		{
			note:        "ref: single value, ground ref and non-ground ref",
			module:      refMod,
			ruleRef:     MustParseRef("ref.multiple.single.value"),
			input:       `{"x": 1, "y": "Y"}`,
			expectedRS:  RuleSet([]*Rule{refMod.Rules[3], refMod.Rules[4]}),
			checkResult: expectOnlyGroundRefs(false),
		},
		{
			note:        "ref: single value, var in ref",
			module:      refMod,
			ruleRef:     MustParseRef("ref.single.value.key[k]"),
			input:       `{"k": 1, "v": 2}`,
			expectedRS:  RuleSet([]*Rule{refMod.Rules[1]}),
			checkResult: expectOnlyGroundRefs(false),
		},
		{
			note:        "ref: multi value, ground ref",
			module:      refMod,
			ruleRef:     MustParseRef("ref.multi.value.ground"),
			input:       `{"x": 1}`,
			expectedRS:  RuleSet([]*Rule{refMod.Rules[2]}),
			checkResult: expectOnlyGroundRefs(true),
		},
		// {
		// 	note:       "ref: multi value, var in ref",
		// 	mod:        refMod,
		// 	ruleRef:    MustParseRef("ref.multi.value.key[k]"),
		// 	input:      `{"k": 1, "v": 2}`,
		// 	expectedRS: RuleSet([]*Rule{refMod.Rules[3]}),
		// },
		{
			note: "var assignments: var = ref; var = value",
			module: module(`package test
			p if {
				x = input.foo
				x = "bar"
			}`),
			ruleset: "p",
			input:   `{"foo": "bar"}`,
			expectedRS: []string{
				`p if { x = input.foo; x = "bar" }`,
			},
		},
		{
			note: "var assignments: var = ref; var = value (no match)",
			module: module(`package test
			p if {
				z = input.foo
				z = "bar"
			}`),
			ruleset:    "p",
			input:      `{"foo": "baz"}`,
			expectedRS: []string{},
		},
		{
			note: "var assignments: var = value; var = ref (reverse order)",
			module: module(`package test
			p if {
				y = "bar"
				y = input.foo
			}`),
			ruleset: "p",
			input:   `{"foo": "bar"}`,
			expectedRS: []string{
				`p if { y = "bar"; y = input.foo }`,
			},
		},
		{
			note: "var assignments: var = value; var = ref (reverse order, no match)",
			module: module(`package test
			p if {
				y = "bar"
				y = input.foo
			}`),
			ruleset:    "p",
			input:      `{"foo": "baz"}`,
			expectedRS: []string{},
		},
		{
			note: "var assignments: value = var; ref = var",
			module: module(`package test
			p if {
				"bar" = x
				input.foo = x
			}`),
			ruleset: "p",
			input:   `{"foo": "bar"}`,
			expectedRS: []string{
				`p if { "bar" = x; input.foo = x }`,
			},
		},
		{
			note: "var assignments: value = var; ref = var (no match)",
			module: module(`package test
			p if {
				"bar" = x
				input.foo = x
			}`),
			ruleset:    "p",
			input:      `{"foo": "baz"}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: rhs = value (no match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"admin", "foo"})
			}`), // this is `p if input.role in {"admin", "foo"}` sent through the compiler
			ruleset:    "p",
			input:      `{"role": "bar"}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: rhs = value",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"admin", "foo"})
			}`),
			ruleset: "p",
			input:   `{"role": "foo"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, {"admin", "foo"}) }`},
		},
		{
			note: "internal.member_2: rhs = value (other match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"admin", "foo"})
			}`),
			ruleset: "p",
			input:   `{"role": "admin"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, {"admin", "foo"}) }`},
		},
		{
			note: "internal.member_2: lhs = value (2 out of 3)",
			module: module(`package test
			p if {
				x = "a"
				x in input.foo
			}
			p if {
				x = "b"
				x in input.foo
			}
			p if {
				x = "c"
				x in input.foo
			}
			`),
			ruleset: "p",
			input:   `{"foo": {"a", "b"}}`,
			expectedRS: []string{
				`p if { x = "a"; x in input.foo }`,
				`p if { x = "b"; x in input.foo }`,
			},
		},
		{
			note: "internal.member_2: lhs = constant collection",
			module: module(`package test
			p if {
				x = ["a"]
				x in input.foo
			}`),
			ruleset: "p",
			input:   `{"foo": [["a"]]}`,
			expectedRS: []string{
				`p if { x = ["a"]; x in input.foo }`,
			},
		},
		{
			note: "internal.member_2: rhs = value (2 out of 3)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"a", "b", "c"})
			}
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"x", "b", "z"})
			}
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"x", "y", "z"})
			}`),
			ruleset: "p",
			input:   `{"role": "b"}`,
			expectedRS: []string{
				`p if {	__local0__ = input.role; internal.member_2(__local0__, {"a", "b", "c"}) }`,
				`p if {	__local0__ = input.role; internal.member_2(__local0__, {"x", "b", "z"}) }`,
			},
		},
		{
			note: "internal.member_2: unknown value triggers traverseUnknown (duplicate prevention)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"admin", "foo"})
			}`),
			ruleset:  "p",
			unknowns: []string{`input.role`},
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, {"admin", "foo"}) }`},
		},
		{
			note: "internal.member_2: object values in rhs (match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"k1": "admin", "k2": "user"})
			}`),
			ruleset: "p",
			input:   `{"role": "admin"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, {"k1": "admin", "k2": "user"}) }`},
		},
		{
			note: "internal.member_2: object values in rhs (no match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"k1": "admin", "k2": "user"})
			}`),
			ruleset:    "p",
			input:      `{"role": "guest"}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: var member in rhs makes the ref unconstrained",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = input.other
				internal.member_2(__local0__, {"admin", __local1__})
			}
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, {"admin", "user"})
			}`),
			ruleset: "p",
			input:   `{"role": "guest", "other": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = input.other; internal.member_2(__local0__, {"admin", __local1__}) }`},
		},
		{
			note: "internal.member_2: var member in rhs bound to a constant (no match, but still a candidate)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = "someone"
				internal.member_2(__local0__, {"admin", __local1__})
			}`),
			ruleset: "p",
			input:   `{"role": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = "someone"; internal.member_2(__local0__, {"admin", __local1__}) }`},
		},
		{
			note: "internal.member_2: var member in rhs (no match, but still a candidate)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = input.other
				internal.member_2(__local0__, {"admin", __local1__})
			}`),
			ruleset: "p",
			input:   `{"role": "guest", "other": "someoneelse"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = input.other; internal.member_2(__local0__, {"admin", __local1__}) }`},
		},
		{
			note: "internal.member_2: var nested in an rhs member",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = input.other
				internal.member_2(__local0__, {["admin"], [__local1__]})
			}`),
			ruleset: "p",
			input:   `{"role": ["guest"], "other": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = input.other; internal.member_2(__local0__, {["admin"], [__local1__]}) }`},
		},
		{
			note: "internal.member_2: rhs local bound to a constant collection",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = {"admin", "user"}
				internal.member_2(__local0__, __local1__)
			}
			p if {
				__local0__ = input.role
				__local1__ = {"x", "y"}
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "user"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = {"admin", "user"}; internal.member_2(__local0__, __local1__) }`},
		},
		{
			note: "internal.member_2: rhs local bound to a collection with a var member",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = input.other
				__local2__ = {"admin", __local1__}
				internal.member_2(__local0__, __local2__)
			}`),
			ruleset: "p",
			input:   `{"role": "guest", "other": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = input.other; __local2__ = {"admin", __local1__}; internal.member_2(__local0__, __local2__) }`},
		},
		{
			// Elements of a collection literal in `x in [...]` are inserted
			// as-is; a non-scalar element (object or set) can't be indexed
			// precisely and falls back to the "any" node: the rule stays a
			// candidate for every input, and body evaluation decides.
			note: "internal.member_2: composite (object) element in rhs array (no match, but still a candidate)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, [{"nested": 1}])
			}`),
			ruleset: "p",
			input:   `{"role": "other"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, [{"nested": 1}]) }`},
		},
		{
			// Same fallback as above, for the other composite type in the case (Set).
			note: "internal.member_2: composite (set) element in rhs array (candidate regardless of match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, [{1, 2}])
			}`),
			ruleset: "p",
			input:   `{"role": "other"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, [{1, 2}]) }`},
		},
		{
			// insertArray's handling of array elements had the same gap for
			// nested arrays specifically (no "any" fallback for a non-scalar
			// head element), independent of the object/set case above. Unlike
			// that case, this fallback lives under the ref's "array" child (not
			// its top-level "any" node), so it only makes the rule a candidate
			// for inputs that are themselves arrays of matching length - it
			// doesn't degrade indexing for unrelated input types.
			note: "internal.member_2: nested array-in-array element in rhs (array input still a candidate)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, [[[1, 2]], [[3, 4]]])
			}`),
			ruleset: "p",
			input:   `{"role": [[9, 9]]}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, [[[1, 2]], [[3, 4]]]) }`},
		},
		{
			// A non-array input can never equal either collection element (both
			// are arrays), so the index stays precise here: no panic, and no
			// over-broad "any" fallback leaking into unrelated input types.
			note: "internal.member_2: nested array-in-array element in rhs (scalar input not a candidate)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, [[[1, 2]], [[3, 4]]])
			}`),
			ruleset:    "p",
			input:      `{"role": "other"}`,
			expectedRS: []string{},
		},
		{
			// insertArray's fallback for a non-scalar, non-array head element
			// (object/set nested inside an array, as opposed to the object/set
			// case above which is a direct element of the outer collection)
			// exercises the same "any" branch as the *Array case just above, but
			// for Object/Set.
			note: "internal.member_2: composite (object) element nested inside array element in rhs (candidate regardless of match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				internal.member_2(__local0__, [[1, {"nested": 1}]])
			}`),
			ruleset: "p",
			input:   `{"role": [1, "x"]}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; internal.member_2(__local0__, [[1, {"nested": 1}]]) }`},
		},
		{
			note: "internal.member_2: var with array value in rhs (match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = ["admin", "user"]
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "admin"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = ["admin", "user"]; internal.member_2(__local0__, __local1__) }`},
		},
		{
			note: "internal.member_2: var with array value in rhs (no match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = ["admin", "user"]
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset:    "p",
			input:      `{"role": "guest"}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: var with empty array in rhs (one other match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = []
				internal.member_2(__local0__, __local1__)
			}
			p if {
				__local0__ = input.role
				__local1__ = ["admin", "guest"]
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = []; internal.member_2(__local0__, __local1__) }`,
				`p if { __local0__ = input.role; __local1__ = ["admin", "guest"]; internal.member_2(__local0__, __local1__) }`,
			},
		},
		{
			note: "internal.member_2: var with empty array in rhs (no index)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = []
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "guest"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = []; internal.member_2(__local0__, __local1__) }`,
			},
		},
		{
			note: "internal.member_2: var with empty array in rhs (one other is mismatch)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = []
				internal.member_2(__local0__, __local1__)
			}
			p if {
				__local0__ = input.role
				__local1__ = ["admin", "guest"]
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "user"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = []; internal.member_2(__local0__, __local1__) }`,
			},
		},
		{
			note: "internal.member_2: var with set value in rhs (match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = {"admin", "user"}
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset: "p",
			input:   `{"role": "admin"}`,
			expectedRS: []string{
				`p if { __local0__ = input.role; __local1__ = {"admin", "user"}; internal.member_2(__local0__, __local1__) }`},
		},
		{
			note: "internal.member_2: var with set value in rhs (no match)",
			module: module(`package test
			p if {
				__local0__ = input.role
				__local1__ = {"admin", "user"}
				internal.member_2(__local0__, __local1__)
			}`),
			ruleset:    "p",
			input:      `{"role": "guest"}`,
			expectedRS: []string{},
		},
		{
			note: "functions: member_2 in function, arg not matching",
			module: module(`package test
			member2_f(a) if a in {"a", "b"}`),
			ruleset:    "member2_f",
			args:       []Value{String("c")},
			expectedRS: []string{},
		},
		{
			note: "functions: member_2 in function, arg matching",
			module: module(`package test
			member2_f(a) if a in {"a", "b"}`),
			ruleset: "member2_f",
			args:    []Value{String("a")},
			expectedRS: []string{
				`member2_f(a) = true if { a in {"a", "b"} }`,
			},
		},
		{
			note: "internal.member_2: reverse - scalar in collection (match)",
			module: module(`package test
			p if {
				__local0__ = input.roles
				internal.member_2("admin", __local0__)
			}`),
			ruleset: "p",
			input:   `{"roles": ["admin", "user"]}`,
			expectedRS: []string{
				`p if { __local0__ = input.roles; internal.member_2("admin", __local0__) }`},
		},
		{
			note: "internal.member_2: reverse - scalar in collection (no match)",
			module: module(`package test
			p if {
				__local0__ = input.roles
				internal.member_2("guest", __local0__)
			}`),
			ruleset:    "p",
			input:      `{"roles": ["admin", "user"]}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: reverse - var in collection (match)",
			module: module(`package test
			p if {
				__local0__ = input.roles
				__local1__ = "admin"
				internal.member_2(__local1__, __local0__)
			}`),
			ruleset: "p",
			input:   `{"roles": ["admin", "user"]}`,
			expectedRS: []string{
				`p if { __local0__ = input.roles; __local1__ = "admin"; internal.member_2(__local1__, __local0__) }`},
		},
		{
			note: "internal.member_2: reverse - var in collection (no match)",
			module: module(`package test
			p if {
				__local0__ = input.roles
				__local1__ = "guest"
				internal.member_2(__local1__, __local0__)
			}`),
			ruleset:    "p",
			input:      `{"roles": ["admin", "user"]}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: reverse - scalar in set (match)",
			module: module(`package test
			p if {
				__local0__ = input.items
				internal.member_2("b", __local0__)
			}`),
			ruleset: "p",
			input:   `{"items": {"a", "b", "c"}}`,
			expectedRS: []string{
				`p if { __local0__ = input.items; internal.member_2("b", __local0__) }`},
		},
		{
			note: "internal.member_2: reverse - scalar in set (no match)",
			module: module(`package test
			p if {
				__local0__ = input.items
				internal.member_2("z", __local0__)
			}`),
			ruleset:    "p",
			input:      `{"items": {"a", "b", "c"}}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: reverse - number in array (match)",
			module: module(`package test
			p if {
				__local0__ = input.nums
				internal.member_2(2, __local0__)
			}`),
			ruleset: "p",
			input:   `{"nums": [1, 2, 3]}`,
			expectedRS: []string{
				`p if { __local0__ = input.nums; internal.member_2(2, __local0__) }`},
		},
		{
			note: "internal.member_2: reverse - number in array (no match)",
			module: module(`package test
			p if {
				__local0__ = input.nums
				internal.member_2(99, __local0__)
			}`),
			ruleset:    "p",
			input:      `{"nums": [1, 2, 3]}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: reverse - scalar in object values (match)",
			module: module(`package test
			p if {
				__local0__ = input.obj
				internal.member_2("bar", __local0__)
			}`),
			ruleset: "p",
			input:   `{"obj": {"a": "foo", "b": "bar"}}`,
			expectedRS: []string{
				`p if { __local0__ = input.obj; internal.member_2("bar", __local0__) }`},
		},
		{
			note: "internal.member_2: reverse - scalar in object values (no match)",
			module: module(`package test
			p if {
				__local0__ = input.obj
				internal.member_2("baz", __local0__)
			}`),
			ruleset:    "p",
			input:      `{"obj": {"a": "foo", "b": "bar"}}`,
			expectedRS: []string{},
		},
		{
			note: "internal.member_2: reverse - non-scalar not indexed",
			module: module(`package test
			p if {
				__local0__ = input.items
				internal.member_2({"foo": "bar"}, __local0__)
			}`),
			ruleset: "p",
			input:   `{"items": [{"foo": "buz"}]}`, // not a match!
			expectedRS: []string{
				`p if { __local0__ = input.items; internal.member_2({"foo": "bar"}, __local0__) }`},
		},
		{
			note: "wildcard ref equality: input.roles[_] == \"admin\" indexed like \"admin\" in input.roles (match)",
			module: module(`package test
			p if {
				input.roles[_] == "admin"
			}
			p if {
				"admin" in input.roles
			}`),
			ruleset: "p",
			input:   `{"roles": ["admin", "user"]}`,
			expectedRS: []string{
				`p if { equal(input.roles[_], "admin") }`,
				`p if { internal.member_2("admin", input.roles) }`,
			},
		},
		{
			note: "wildcard ref equality: input.roles[_] == \"admin\" indexed like \"admin\" in input.roles (no match)",
			module: module(`package test
			p if {
				input.roles[_] == "admin"
			}
			p if {
				"admin" in input.roles
			}`),
			ruleset:    "p",
			input:      `{"roles": ["user", "guest"]}`,
			expectedRS: []string{},
		},
		{
			note: "equality and membership on one ref: collection",
			module: module(`package test
			p if { input.r == "admin" }
			p if { "admin" in input.r }
			p if { input.r[_] == "admin" }`),
			ruleset: "p",
			input:   `{"r": ["admin"]}`,
			expectedRS: []string{
				`p if { internal.member_2("admin", input.r) }`,
				`p if { equal(input.r[_], "admin") }`,
			},
		},
		{
			note: "equality and membership on one ref: scalar",
			module: module(`package test
			p if { input.r == "admin" }
			p if { "admin" in input.r }
			p if { input.r[_] == "admin" }`),
			ruleset: "p",
			input:   `{"r": "admin"}`,
			expectedRS: []string{
				`p if { equal(input.r, "admin") }`,
			},
		},
		{
			note: "membership in an object's values",
			module: module(`package test
			p if { input.r == "admin" }
			p if { "admin" in input.r }`),
			ruleset: "p",
			input:   `{"r": {"role": "admin"}}`,
			expectedRS: []string{
				`p if { internal.member_2("admin", input.r) }`,
			},
		},
		{
			note: "wildcard ref equality: reverse order value == ref[_] (match)",
			module: module(`package test
			p if {
				"admin" == input.roles[_]
			}`),
			ruleset: "p",
			input:   `{"roles": ["admin", "user"]}`,
			expectedRS: []string{
				`p if { equal("admin", input.roles[_]) }`,
			},
		},
		{
			note: "array pattern and scalar membership on same ref (regression test for revert in v1.14.1)",
			module: module(`package test
			allow if {
				__local2__ = input.parsed_path
				count(__local2__, __local0__)
				minus(__local0__, 1, __local1__)
				input.parsed_path[__local1__] = "access-approvers"
			}

			allow if {
				# previously, the presence of this rule would mess up the RI lookup results -- even
				# though it had nothing to do with the matching rule
				input.parsed_path = ["some", "other", "endpoint", "unrelated-policy", _]
			}`),
			ruleset: "allow",
			input:   `{"parsed_path": ["some", "other", "endpoint", "xyz", "access-approvers"]}`,
			expectedRS: []string{
				`allow if { __local2__ = input.parsed_path; count(__local2__, __local0__); minus(__local0__, 1, __local1__); input.parsed_path[__local1__] = "access-approvers" }`,
			},
		},
		{
			note:       "iterated literal: value",
			module:     literalMod,
			ruleset:    "value",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[1]},
		},
		{
			note:       "iterated literal: array",
			module:     literalMod,
			ruleset:    "array",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[3]},
		},
		{
			note:       "iterated literal: input ref",
			module:     literalMod,
			ruleset:    "input_ref",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[5]},
		},
		{
			note:       "iterated literal: data ref",
			module:     literalMod,
			ruleset:    "data_ref",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[7]},
		},
		{
			note:       "iterated literal: collection lookup",
			module:     literalMod,
			ruleset:    "lookup",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[9]},
		},
		{
			note:       "iterated literal: through a chain of locals",
			module:     literalMod,
			ruleset:    "alias",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[11]},
		},
		{
			note:       "iterated literal: bound to a local first",
			module:     literalMod,
			ruleset:    "named",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[13]},
		},
		{
			note:       "iterated literal: two locals",
			module:     literalMod,
			ruleset:    "two_locals",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[15]},
		},
		{
			note:       "iterated literal: more elements than a rule may have paths",
			module:     literalMod,
			ruleset:    "many_paths",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[16], literalMod.Rules[17]},
		},
		{
			note:       "iterated literal: more collections than a rule may have paths",
			module:     literalMod,
			ruleset:    "many_lookups",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[19]},
		},
		{
			note:       "iterated literal: a non-scalar element",
			module:     literalMod,
			ruleset:    "non_scalar",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[20], literalMod.Rules[21]},
		},
		{
			note:       "iterated input: not a literal",
			module:     literalMod,
			ruleset:    "from_input",
			input:      literalInput,
			data:       literalData,
			expectedRS: RuleSet{literalMod.Rules[22], literalMod.Rules[23]},
		},
		{
			note:    "iterated literal: keys and values in pairs",
			module:  literalMod,
			ruleset: "pairs",
			input:   `{"subject": "alice"}`,
			data: `{"groups": {
				"users": {"perms": {"read": {"alice": true}, "write": {}}},
				"admins": {"perms": {"read": {}, "write": {"alice": true}}},
				"ops": {"perms": {"write": {"bob": true}}}
			}}`,
			expectedRS: RuleSet{literalMod.Rules[25]},
		},
		{
			note:       "collection key: a number addresses the string key of the same text",
			module:     lookupKeyMod,
			ruleset:    "number_key",
			input:      `{"id": 123}`,
			data:       `{"roles": {"123": true}}`,
			expectedRS: RuleSet{lookupKeyMod.Rules[0]},
		},
		{
			note:       "collection key: a decimal number as the store read forms it",
			module:     lookupKeyMod,
			ruleset:    "number_key",
			input:      `{"id": 1.5}`,
			data:       `{"roles": {"1.5": true}}`,
			expectedRS: RuleSet{lookupKeyMod.Rules[0]},
		},
		{
			note:       "collection key: number key absent",
			module:     lookupKeyMod,
			ruleset:    "number_key",
			input:      `{"id": 124}`,
			data:       `{"roles": {"123": true}}`,
			expectedRS: []string{},
		},
		{
			note:       "collection key: a boolean addresses nothing",
			module:     lookupKeyMod,
			ruleset:    "number_key",
			input:      `{"id": true}`,
			data:       `{"roles": {"123": true}}`,
			expectedRS: []string{},
		},
		{
			note:       "element: compared to a scalar",
			module:     elementMod,
			ruleset:    "element_eq",
			input:      `{"subjects": ["bob", "admin"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[0]},
		},
		{
			note:       "element: of a set, compared to a scalar",
			module:     elementMod,
			ruleset:    "element_eq",
			input:      `{"subjects": {"bob", "admin"}}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[0]},
		},
		{
			note:       "element: through a chain of locals",
			module:     elementMod,
			ruleset:    "element_alias",
			input:      `{"subjects": ["bob", "admin"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[2]},
		},
		{
			note:       "element: of a collection in base data",
			module:     elementMod,
			ruleset:    "element_data",
			input:      `{}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[4]},
		},
		{
			note:       "element: compared in an or",
			module:     elementMod,
			ruleset:    "element_or",
			input:      `{"subjects": ["bob", "admin"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[6]},
		},
		{
			note:       "element: values of an object",
			module:     elementMod,
			ruleset:    "element_values",
			input:      `{"obj": {"a": "admin"}}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[8]},
		},
		{
			note:       "element: keys of an object are not values",
			module:     elementMod,
			ruleset:    "element_values",
			input:      `{"obj": {"admin": "x"}}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
		{
			note:       "element: compared to a non-scalar",
			module:     elementMod,
			ruleset:    "element_non_scalar",
			input:      `{"subjects": [["admin"]]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[10], elementMod.Rules[11]},
		},
		{
			note:       "element: keys a lookup",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{"subjects": ["dave", "alice"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[12]},
		},
		{
			note:       "element: keys a lookup, none in it",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{"subjects": ["dave"]}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
		{
			note:       "element: keys a lookup, of an object's values",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{"subjects": {"a": "dave", "b": "alice"}}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[12]},
		},
		{
			note:       "element: keys a lookup, no collection",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{"subjects": "alice"}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
		{
			note:       "element: keys a lookup, nothing there",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
		{
			note:       "element: keys a lookup, unknown",
			module:     elementMod,
			ruleset:    "element_lookup",
			input:      `{}`,
			data:       elementData,
			unknowns:   []string{"input.subjects"},
			expectedRS: RuleSet{elementMod.Rules[12], elementMod.Rules[13]},
		},
		{
			note:       "element: keys lookups in an or",
			module:     elementMod,
			ruleset:    "element_lookup_or",
			input:      `{"subjects": ["dave", "bob"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[14]},
		},
		{
			note:       "element: keys lookups picked from a literal",
			module:     elementMod,
			ruleset:    "element_lookup_literal",
			input:      `{"subjects": ["dave", "bob"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[16]},
		},
		{
			note:       "element: in a literal",
			module:     elementMod,
			ruleset:    "element_in",
			input:      `{"subjects": ["bob", "ops"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[18]},
		},
		{
			note:       "element: in a literal, none in it",
			module:     elementMod,
			ruleset:    "element_in",
			input:      `{"subjects": ["bob"]}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
		{
			note:       "element: in a literal, of an object's values",
			module:     elementMod,
			ruleset:    "element_in",
			input:      `{"subjects": {"a": "root"}}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[19]},
		},
		{
			note:       "element: in a literal holding a non-scalar",
			module:     elementMod,
			ruleset:    "element_in_non_scalar",
			input:      `{"subjects": [["ops"]]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[20]},
		},
		{
			note:       "element: in literals, at one key of two collections",
			module:     elementMod,
			ruleset:    "element_in_same_key",
			input:      `{"subjects": ["admin"], "requests": ["docs"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[22]},
		},
		{
			// The index does not relate the keys: evaluation rejects this one.
			note:       "element: in literals, at different keys of two collections",
			module:     elementMod,
			ruleset:    "element_in_same_key",
			input:      `{"subjects": ["admin", "x"], "requests": ["x", "docs"]}`,
			data:       elementData,
			expectedRS: RuleSet{elementMod.Rules[22]},
		},
		{
			note:       "element: in literals, one collection without its value",
			module:     elementMod,
			ruleset:    "element_in_same_key",
			input:      `{"subjects": ["admin"], "requests": ["x"]}`,
			data:       elementData,
			expectedRS: RuleSet{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			mod := mod
			if tc.module != nil {
				mod = tc.module
			}
			rules := []*Rule{}
			for _, rule := range mod.Rules {
				if tc.ruleRef == nil {
					if rule.Head.Name == Var(tc.ruleset) {
						rules = append(rules, rule)
					}
				} else {
					if rule.Head.Ref().HasPrefix(tc.ruleRef) {
						rules = append(rules, rule)
					}
				}
			}
			if len(rules) == 0 {
				t.Fatal("selected empty ruleset")
			}

			var input *Term
			if tc.input != "" {
				input = MustParseTerm(tc.input)
			}

			var data *Term
			if tc.data != "" {
				data = MustParseTerm(tc.data)
			}

			var expectedRS RuleSet

			switch e := tc.expectedRS.(type) {
			case []string:
				for _, r := range e {
					expectedRS.Add(MustParseRuleWithOpts(r, opts))
				}
			case RuleSet:
				expectedRS = e
			default:
				panic("Unexpected test case: expected value")
			}

			isVirtual := tc.isVirtual
			if isVirtual == nil {
				isVirtual = func(Ref) bool { return false }
			}

			index := newBaseDocEqIndex(isVirtual)

			if !index.Build(rules) {
				t.Fatal("Expected index build to succeed")
			}

			var unknownRefs Set

			if len(tc.unknowns) > 0 {
				unknownRefs = NewSet()
				for _, s := range tc.unknowns {
					unknownRefs.Add(MustParseTerm(s))
				}
			}

			result, err := index.Lookup(testResolver{input: input, data: data, unknownRefs: unknownRefs, args: tc.args})
			if err != nil {
				t.Fatalf("Unexpected error during index lookup: %v", err)
			}
			assertLazyAgrees(t, isVirtual, rules, false, testResolver{input: input, data: data, unknownRefs: unknownRefs, args: tc.args}, result)

			if tc.checkResult != nil {
				tc.checkResult(t, result)
			}

			if !NewRuleSet(result.Rules...).Equal(expectedRS) {
				t.Fatalf("Expected ruleset %v but got: %v", expectedRS, result.Rules)
			}

			if result.Default == nil && tc.expectedDR != nil {
				t.Fatal("Expected default rule but got nil")
			} else if result.Default != nil && tc.expectedDR == nil {
				t.Fatalf("Unexpected default rule %v", result.Default)
			} else if result.Default != nil && tc.expectedDR != nil && !result.Default.Equal(tc.expectedDR) {
				t.Fatalf("Expected default rule %v but got: %v", tc.expectedDR, result.Default)
			}

			if result.Else != nil {
				t.Fatalf("unexpected else rule(s): %v", result.Else)
			}
		})
	}

}

func TestBaseDocEqIndexingPriorities(t *testing.T) {

	module := module(`
	package test

	p if {						# r1
		false
	} else if {					# r2
		input.x = "x1"
		input.y = "y1"
	} else if {					# r3
		input.z = "z1"
	}

	p if {						# r4
		input.x = "x1"
	}

	p if {						# r5
		input.z = "z2"
	} else if {					# r6
		input.z = "z1"
	}
	`)

	index := newBaseDocEqIndex(func(Ref) bool { return false })

	ok := index.Build(module.Rules)
	if !ok {
		t.Fatal("Expected index build to succeed")
	}

	input := MustParseTerm(`{"x": "x1", "y": "y1", "z": "z1"}`)

	result, err := index.Lookup(testResolver{input: input})
	if err != nil {
		t.Fatalf("Unexpected error during index lookup: %v", err)
	}

	expectedRules := NewRuleSet(
		module.Rules[0],
		module.Rules[1],
		module.Rules[2].Else)

	expectedElse := map[*Rule]RuleSet{
		module.Rules[0]: []*Rule{
			module.Rules[0].Else,
			module.Rules[0].Else.Else,
		},
	}

	if result.Default != nil {
		t.Fatal("Expected default rule to be nil")
	}

	if !NewRuleSet(result.Rules...).Equal(expectedRules) {
		t.Fatalf("Expected rules to be %v but got: %v", expectedRules, result.Rules)
	}

	r1 := module.Rules[0]

	if !NewRuleSet(result.Else[r1]...).Equal(expectedElse[r1]) {
		t.Fatalf("Expected else to be %v but got: %v", result.Else[r1], expectedElse[r1])
	}
}

func TestBaseDocEqIndexingErrors(t *testing.T) {
	index := newBaseDocEqIndex(func(Ref) bool {
		return false
	})

	module := module(`
	package ex

	p if { input.raise_error = 1 }`)

	if !index.Build(module.Rules) {
		t.Fatal("Expected index to build")
	}

	_, err := index.Lookup(testResolver{
		input:   MustParseTerm(`{}`),
		failRef: MustParseRef("input.raise_error")})

	if err == nil || err.Error() != "some error" {
		t.Fatalf("Expected error but got: %v", err)
	}

	index = newBaseDocEqIndex(func(Ref) bool { return true })
	if index.Build(nil) {
		t.Fatal("Expected index build to fail")
	}
}

func TestProjectionInsert(t *testing.T) {
	ref := MustParseRef("input.x")
	anyValue := projected{ref: ref, condValue: condValue{value: Var("x")}}
	val := func(v int) projected { return projected{ref: ref, condValue: condValue{value: InternedTerm(v).Value}} }

	tests := []struct {
		note   string
		insert []projected
		exp    []Value
	}{
		{
			note:   "value narrows an any-value index",
			insert: []projected{anyValue, val(1)},
			exp:    []Value{Number("1")},
		},
		{
			note:   "an any-value index does not widen a value",
			insert: []projected{val(1), anyValue},
			exp:    []Value{Number("1"), Var("x")},
		},
		{
			note:   "the same value twice is one index",
			insert: []projected{val(1), val(1)},
			exp:    []Value{Number("1")},
		},
		{
			note:   "distinct values are both kept",
			insert: []projected{val(1), val(2)},
			exp:    []Value{Number("1"), Number("2")},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			var p projection
			for _, v := range tc.insert {
				p.insert(v)
			}

			act := make([]Value, 0, len(p.unconditional))
			for _, v := range p.unconditional {
				act = append(act, v.value)
			}
			if !slices.EqualFunc(act, tc.exp, ValueEqual) {
				t.Errorf("expected values %v, got %v", tc.exp, act)
			}
		})
	}
}

func TestSplitString(t *testing.T) {
	tests := []struct {
		input  string
		delims string
		exp    []string
	}{
		{
			input:  "foo:bar:baz",
			delims: ":",
			exp:    []string{"foo", "bar", "baz"},
		},
		{
			input:  ":foo:",
			delims: ":",
			exp:    []string{"", "foo", ""},
		},
		{
			input:  `foo\:bar`,
			delims: ":",
			exp:    []string{`foo\`, "bar"},
		},
		{
			input:  "foo::bar",
			delims: ":",
			exp:    []string{"foo", "", "bar"},
		},
		{
			input:  "foo:bar.baz",
			delims: ":.",
			exp:    []string{"foo", "bar", "baz"},
		},

		{
			// U+00B7 MIDDLE DOT is the delimiter. The last byte of U+00F7
			// DIVISION SIGN is 0xB7, which is not itself that delimiter.
			input:  "user\u00b7\u00f7x",
			delims: "\u00b7",
			exp:    []string{"user", "\u00f7x"},
		},
		{
			input:  "user\u00b7a\u00b7b",
			delims: "\u00b7",
			exp:    []string{"user", "a", "b"},
		},
		{
			input:  "a\u00f7b",
			delims: "\u00b7",
			exp:    []string{"a\u00f7b"},
		},
		{
			input:  "foo\u00b7bar.baz",
			delims: "\u00b7.",
			exp:    []string{"foo", "bar", "baz"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			result := splitString(tc.input, tc.delims)
			if len(result) != len(tc.exp) {
				t.Fatalf("Expected %v but got %v", tc.exp, result)
			}
			for i := range result {
				if result[i] != tc.exp[i] {
					t.Fatalf("Expected %v in pos %v but got %v", tc.exp[i], i, result[i])
				}
			}
		})
	}
}

func TestGetAllRules(t *testing.T) {
	module := module(`
	package test

	default p = 42

	p if {
		input.x = "x1"
		input.y = "y1"
	} else if {
		true
	} else if {
		input.z = "z1"
	}

	p if {
		input.z = "z1"
	}
	`)

	index := newBaseDocEqIndex(func(Ref) bool { return false })

	ok := index.Build(module.Rules)
	if !ok {
		t.Fatal("Expected index build to succeed")
	}

	result, err := index.AllRules(testResolver{input: MustParseTerm(`{}`)})
	if err != nil {
		t.Fatalf("Unexpected error during index lookup: %v", err)
	}

	expectedRules := NewRuleSet(
		module.Rules[1],
		module.Rules[2])

	expectedElse := map[*Rule]RuleSet{
		module.Rules[1]: []*Rule{
			module.Rules[1].Else,
			module.Rules[1].Else.Else,
		},
	}

	if !NewRuleSet(result.Rules...).Equal(expectedRules) {
		t.Fatalf("Expected rules to be %v but got: %v", expectedRules, result.Rules)
	}

	r1 := module.Rules[1]

	if !NewRuleSet(result.Else[r1]...).Equal(expectedElse[r1]) {
		t.Fatalf("Expected else to be %v but got: %v", result.Else[r1], expectedElse[r1])
	}
}

func TestGetAllRulesInternalMember2(t *testing.T) {
	module := module(`
	package test

	p if {
		x = input.fruit
		x in {"apple", "pear"}
	}
	`)

	index := newBaseDocEqIndex(func(Ref) bool { return false })

	ok := index.Build(module.Rules)
	if !ok {
		t.Fatal("Expected index build to succeed")
	}

	result, err := index.AllRules(testResolver{input: MustParseTerm(`{}`)})
	if err != nil {
		t.Fatalf("Unexpected error during index lookup: %v", err)
	}

	expectedRules := NewRuleSet(module.Rules[0])

	if !NewRuleSet(result.Rules...).Equal(expectedRules) {
		t.Fatalf("Expected rules to be %v but got: %v", expectedRules, result.Rules)
	}

	if len(result.Else) > 0 {
		t.Fatalf("Expected no else rules but got: %v", result.Else)
	}
}

func TestSkipIndexing(t *testing.T) {

	module := module(`package test

	p if {
		internal.print("here")
		input.foo = 7
	} else = false if {
		input.bar = 8
	} else = true if {
		internal.print("here 2")
		input.bar = 9
	}

	p if {
		input.foo = 9
	}`)

	index := newBaseDocEqIndex(func(Ref) bool { return false })

	ok := index.Build(module.Rules)
	if !ok {
		t.Fatal("expected index build to succeed")
	}

	result, err := index.Lookup(testResolver{input: MustParseTerm(`{}`)})
	if err != nil {
		t.Fatal(err)
	}

	expectedRules := NewRuleSet(module.Rules[0])
	expectedElse := map[*Rule][]*Rule{
		module.Rules[0]: {module.Rules[0].Else.Else},
	}

	if !NewRuleSet(result.Rules...).Equal(expectedRules) {
		t.Fatalf("Expected rules to be %v but got: %v", expectedRules, result.Rules)
	}

	r0 := module.Rules[0]

	if !NewRuleSet(result.Else[r0]...).Equal(expectedElse[r0]) {
		t.Fatalf("Expected else to be %v but got: %v", expectedElse[r0], result.Else[r0])
	}
}

func TestSkipIndexingNestedBody(t *testing.T) {
	logicalOpts := func(popts ParserOptions) ParserOptions {
		popts.Capabilities = CapabilitiesForThisVersion(CapabilitiesExperimentalKeywords(true))
		popts.FutureKeywords = []string{"and", "or", "not"}
		return popts
	}

	// One case per expression shape that holds a body of its own. In each, the
	// print sits where it cannot be lifted to the rule body: inside an `every`
	// or `not` body, in an `or` branch that only runs when the other branch is
	// undefined, or -- for `and` -- printing a value bound inside the operand's
	// own scope.
	tests := []struct {
		note   string
		nested string
	}{
		{"every", `every v in [1] { internal.print("here"); v == 2 }`},
		{"and", `{some v in [1]; internal.print(v)} and input.bar == 2`},
		{"or", `input.bar == 2 or {internal.print("here"); input.bar == 3}`},
		{"not", `not { internal.print("here"); input.bar == 2 }`},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			module := module(`package test

			p if {
				`+tc.nested+`
				input.foo == 7
			}

			p if {
				input.foo == 9
			}`, logicalOpts)

			index := newBaseDocEqIndex(func(Ref) bool { return false })

			if !index.Build(module.Rules) {
				t.Fatal("expected index build to succeed")
			}

			// input.foo is 9, so only the second rule can be defined -- but the
			// first rule has to be evaluated anyway, up to the point where it
			// fails, for the nested print to run.
			result, err := index.Lookup(testResolver{input: MustParseTerm(`{"foo": 9}`)})
			if err != nil {
				t.Fatal(err)
			}

			expected := NewRuleSet(module.Rules...)

			if !NewRuleSet(result.Rules...).Equal(expected) {
				t.Fatalf("Expected rules to be %v but got: %v", expected, result.Rules)
			}
		})
	}
}

func TestBaseDocIndexResultEarlyExit(t *testing.T) {

	tests := []struct {
		note            string
		module          *Module
		input           string
		disableIndexing bool
		expectedRS      any
		expectedDR      *Rule
		expectedEE      bool
	}{
		{
			note:       "single rule",
			expectedEE: true,
			module: module(`package test
r if {
	input.x = 1
}
r = 3 if {
	input.y = 2
}`),
			input: `{"x": 1}`,
			expectedRS: []string{
				`r { input.x = 1 }`,
			},
		},
		{
			note:            "no early exit: two rules, indexing disabled",
			disableIndexing: true,
			expectedEE:      false,
			module: module(`package test
r if {
	input.x = 1
}
r = 3 if {
	input.y = 2
}`),
			input: `{"x": 1}`,
			expectedRS: []string{
				`r = 3 { input.y = 2 }`,
				`r { input.x = 1 }`,
			},
		},
		{
			note:            "no early exit: partial object rules, indexing disabled",
			disableIndexing: true,
			expectedEE:      false,
			module: module(`package test
r[k] = 1 if {
	k := "x"
}
r[k] = 2 if {
	k := "x"
}`),
			input: `{}`,
			expectedRS: []string{
				`r[k] = 1 { k := "x" }`,
				`r[k] = 2 { k := "x" }`,
			},
		},
		{
			note:            "two rules, indexing disabled",
			disableIndexing: true,
			expectedEE:      true,
			module: module(`package test
r if {
	input.x = 1
}
r if {
	input.y = 2
}`),
			input: `{"x": 1}`,
			expectedRS: []string{
				`r { input.y = 2 }`,
				`r { input.x = 1 }`,
			},
		},
		{
			note:       "no early exit: different constant value",
			expectedEE: false,
			module: module(`package test
r if {
	input.x = 1
}
r = 2 if {
	input.x = 1
	input.y = 2
}`),
			input: `{"x": 1, "y": 2}`,
			expectedRS: []string{
				`r { input.x = 1 }`,
				`r = 2 { input.x = 1; input.y = 2 }`,
			},
		},
		{
			note:       "same constant value",
			expectedEE: true,
			module: module(`package test
r if {
	input.x = 1
}
r if {
	input.y = 1
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{
			note:       "no early exit: one rule with with non-constant value",
			expectedEE: false,
			module: module(`package test
r if {
	input.x = 1
}
r = x if {
	input.y = 1
	x = "foo"
}`),
			input: `{"x": 1, "y": 1}`,
			expectedRS: []string{
				`r { input.x = 1 }`,
				`r = x { input.y = 1; x = "foo" }`,
			},
		},
		{
			note:       "same ref value (input)",
			expectedEE: true,
			module: module(`package test
r = input.a if {
	input.x = 1
}
r = input.a if {
	input.y = 1
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{
			note:       "same ref value (data)",
			expectedEE: true,
			module: module(`package test
r = data.a if {
	input.x = 1
}
r = data.a if {
	input.y = 1
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{
			note:       "else: same constant value",
			expectedEE: true,
			module: module(`package test
r if {
	input.x = 1
}
else if {
	true
}
r if {
	input.y = 1
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{
			note:       "else: no early exit: different constant value",
			expectedEE: false,
			module: module(`package test
r if {
	input.x = 1
}
else = false if {
	true
}
r if {
	input.y = 1
}`),
			input: `{"x": 1, "y": 1}`,
			expectedRS: []string{
				`r = true { input.x = 1 } else = false { true }`,
				`r = true { input.y = 1 }`,
			},
		},
		{
			note:       "function: single rule",
			expectedEE: true,
			module: module(`package test
r(x) if {
	input.x = x
}
r = 3 if {
	input.y = 2
}`),
			input: `{"x": 1}`,
			expectedRS: []string{
				`r(x) { input.x = x }`,
			},
		},
		{
			note:       "function: no early exit: different constant value",
			expectedEE: false,
			module: module(`package test
r(x) if {
	input.x = x
}
r(y) = 2 if {
	input.x = 1
	input.y = y
}`),
			input: `{"x": 1, "y": 2}`,
			expectedRS: []string{
				`r(x) { input.x = x }`,
				`r(y) = 2 { input.x = 1; input.y = y }`,
			},
		},
		{
			note:       "function: same constant value",
			expectedEE: true,
			module: module(`package test
r(x) if {
	input.x = x
}
r(y) if {
	input.y = y
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{
			note:       "function: no early exit: one with with non-constant value",
			expectedEE: false,
			module: module(`package test
r(x) if {
	input.x = x
}
r(y) = x if {
	input.y = y
	x = "foo"
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{ // NOTE(sr): impossible, the compiler rewrites this
			note:       "function: same ref value (input)",
			expectedEE: true,
			module: module(`package test
r(x) = input.a if {
	input.x = x
}
r(y) = input.a if {
	input.y = y
}`),
			input: `{"x": 1, "y": 1}`,
		},
		{ // NOTE(sr): impossible, the compiler rewrites this
			note:       "function: same ref value (data)",
			expectedEE: true,
			module: module(`package test
r(x) = data.a if {
	input.x = x
}
r(y) = data.a if {
	input.y = y
}`),
			input: `{"x": 1, "y": 1}`,
		},

		// NOTE(sr): The remaining cases record the limitations of the current implementation:
		// Any matching rules whose values contain non-constant values are not compared, and
		// cancel early exit.
		{

			note:       "no early exit: same ref but bound to vars",
			expectedEE: false,
			module: module(`package test
r = v if {
	input.x = 1
	v = input.a
}
r = v if {
	input.y = 1
	v = input.a
}`),
			input: `{"x": 1, "y": 1, "a": "a"}`,
			expectedRS: []string{
				`r = v { input.x = 1; v = input.a }`,
				`r = v { input.y = 1; v = input.a }`,
			},
		},
		{
			note:       "no early exit: same value but with non-ground",
			expectedEE: false,
			module: module(`package test
r = [1, {"a": v}] if {
	input.x = 1
	v = "a"
}
r = [1, {"a": v}] if {
	input.y = 1
	v = "a"
}`),
			input: `{"x": 1, "y": 1}`,
			expectedRS: []string{
				`r = [1, {"a": v}] { input.y = 1; v = "a" }`,
				`r = [1, {"a": v}] { input.x = 1; v = "a" }`,
			},
		},
		{
			note:       "no early exit: one rule, set comprehension value",
			expectedEE: false,
			// NOTE(sr): this is what the indexer gets after rewriting
			//     r = { i | i := data.arr[i] } { true }
			module: module(`package test
r = local0 if {
	local0 = {i | i := data.arr[i]}
}`),
			input: `{}`,
			expectedRS: []string{
				`r = local0 { local0 = {i | i := data.arr[i]} }`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			rules := []*Rule{}
			for _, rule := range tc.module.Rules {
				if rule.Head.Name == Var("r") {
					rules = append(rules, rule)
				}
			}

			var input *Term
			if tc.input != "" {
				input = MustParseTerm(tc.input)
			}

			var expectedRS RuleSet

			switch e := tc.expectedRS.(type) {
			case []string:
				for _, r := range e {
					expectedRS.Add(MustParseRule(r))
				}
			case RuleSet:
				expectedRS = e
			}

			index := newBaseDocEqIndex(func(Ref) bool {
				return false
			})

			if !index.Build(rules) {
				t.Fatal("Expected index build to succeed")
			}

			var unknownRefs Set
			var result *IndexResult
			var err error
			if tc.disableIndexing {
				result, err = index.AllRules(testResolver{input: input, unknownRefs: unknownRefs})
			} else {
				result, err = index.Lookup(testResolver{input: input, unknownRefs: unknownRefs})
			}
			if err != nil {
				t.Fatalf("Unexpected error during index lookup: %v", err)
			}
			assertLazyAgrees(t, func(Ref) bool { return false }, rules, tc.disableIndexing, testResolver{input: input, unknownRefs: unknownRefs}, result)

			if tc.expectedRS != nil && !NewRuleSet(result.Rules...).Equal(expectedRS) {
				t.Errorf("Expected ruleset %v but got: %v", expectedRS, result.Rules)
			}

			if result.Default == nil && tc.expectedDR != nil {
				t.Error("Expected default rule but got nil")
			} else if result.Default != nil && tc.expectedDR == nil {
				t.Errorf("Unexpected default rule %v", result.Default)
			} else if result.Default != nil && tc.expectedDR != nil && !result.Default.Equal(tc.expectedDR) {
				t.Errorf("Expected default rule %v but got: %v", tc.expectedDR, result.Default)
			}

			if exp, act := tc.expectedEE, result.EarlyExit; exp != act {
				t.Errorf("expected 'early-exit' %v, got %v", exp, act)
			}
		})
	}
}

// TestBaseDocEqIndexingAlternatingRefs covers a rule that reaches two
// references by several scalar values each. The first of them converges --
// every alternative keys to one node, which the rest of the path is built from
// -- so the second is indexed too. Ranking such references last is no help
// here: both are ranked last, and one is still first of the two.
//
// Only scalars converge. Affixes and composite values end the rule's path, so
// only the first of two such references is indexed; see oneAffixEnd and
// isComposite.
func TestBaseDocEqIndexingAlternatingRefs(t *testing.T) {
	lookup := func(t *testing.T, index *baseDocEqIndex, resolver testResolver) int {
		t.Helper()
		result, err := index.Lookup(resolver)
		if err != nil {
			t.Fatalf("unexpected error during index lookup: %v", err)
		}
		return len(result.Rules)
	}

	// `x in <collection>` reaches the indexer as internal.member_2, which is
	// the compiler's doing, so these go through it rather than the parser.
	build := func(t *testing.T, module string) *baseDocEqIndex {
		t.Helper()
		c := MustCompileModules(map[string]string{"test.rego": module})
		index := newBaseDocEqIndex(func(Ref) bool { return false })
		if !index.Build(c.Modules["test.rego"].Rules) {
			t.Fatal("expected index build to succeed")
		}
		return index
	}

	t.Run("both references prune", func(t *testing.T) {
		index := build(t, `package test
		p if {
			input.subject in ["alice", "bob"]
			input.action in ["read", "list"]
		}
		p if {
			input.subject in ["alice", "carol"]
			input.action in ["write", "delete"]
		}`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"subject": "alice", "action": "read"}`, 1},
			{`{"subject": "alice", "action": "write"}`, 1},
			{`{"subject": "bob", "action": "read"}`, 1},
			{`{"subject": "bob", "action": "write"}`, 0},  // bob is not in the second rule
			{`{"subject": "carol", "action": "read"}`, 0}, // carol is not in the first
			{`{"subject": "alice", "action": "nope"}`, 0}, // neither action matches
			{`{"subject": "dave", "action": "read"}`, 0},  // neither subject matches
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	t.Run("membership alternatives", func(t *testing.T) {
		index := build(t, `package test
		p if {
			"a" in input.r
			"b" in input.r
			input.y in [1, 2]
		}
		p if {
			input.r == "a"
			input.y in [3, 4]
		}
		p if input.r == "c"
		p if input.r == "d"
		p if input.r == "e"`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"r": ["b"], "y": 1}`, 1},
			{`{"r": "a", "y": 1}`, 0},
			{`{"r": ["a"], "y": 3}`, 0},
			{`{"r": "a", "y": 3}`, 1},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	t.Run("three references prune", func(t *testing.T) {
		index := build(t, `package test
		p if {
			input.a in [1, 2]
			input.b in [3, 4]
			input.c in [5, 6]
		}`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"a": 1, "b": 3, "c": 5}`, 1},
			{`{"a": 2, "b": 4, "c": 6}`, 1},
			{`{"a": 1, "b": 3, "c": 7}`, 0},
			{`{"a": 1, "b": 9, "c": 5}`, 0},
			{`{"a": 9, "b": 3, "c": 5}`, 0},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	// Both references reached by affixes are indexed.
	t.Run("two references reached by affixes", func(t *testing.T) {
		index := build(t, `package test
		p if {
			strings.any_prefix_match(input.path, ["/a", "/b"])
			strings.any_suffix_match(input.name, [".go", ".rego"])
		}`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"path": "/a/x", "name": "q.go"}`, 1},
			{`{"path": "/c/x", "name": "q.go"}`, 0},
			{`{"path": "/a/x", "name": "q.txt"}`, 0},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	// Both ends of one reference are a conjunction the level cannot test: the
	// tries hold leaves, so hanging the rule off both would admit it on either,
	// which is looser than the rule. One end is indexed and the other left to
	// evaluation -- the end whose shortest base string is longest, since that is
	// the one admitting least. See oneAffixEnd.
	t.Run("a collection of arrays and a second reference", func(t *testing.T) {
		index := build(t, `package test
		p if {
			input.x in [[1], [2]]
			input.y == 3
		}`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"x": [1], "y": 3}`, 1},
			{`{"x": [2], "y": 3}`, 1},
			{`{"x": [3], "y": 3}`, 0},
			{`{"x": [1], "y": 4}`, 0},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	t.Run("one reference reached by affixes at both ends indexes one end", func(t *testing.T) {
		for _, tc := range []struct {
			note   string
			module string
			// indexed names the end the lookups below expect to be tested.
			cases map[string]int
		}{
			{
				note: "suffixes are longer, so the suffixes are indexed",
				module: `package test
				p if {
					strings.any_prefix_match(input.path, ["/a", "/b"])
					strings.any_suffix_match(input.path, [".go", ".rego"])
				}`,
				cases: map[string]int{
					`{"path": "/a/x.go"}`:  1,
					`{"path": "/c/x.go"}`:  1,
					`{"path": "/a/x.txt"}`: 0,
					`{"path": "/c/x.txt"}`: 0,
				},
			},
			{
				// Counting the base strings would keep the single prefix here,
				// and every absolute path matches "/".
				note: "one short prefix loses to several longer suffixes",
				module: `package test
				p if {
					strings.any_prefix_match(input.path, ["/"])
					strings.any_suffix_match(input.path, [".go", ".rego"])
				}`,
				cases: map[string]int{
					`{"path": "/x.go"}`:  1,
					`{"path": "/x.txt"}`: 0,
				},
			},
		} {
			t.Run(tc.note, func(t *testing.T) {
				index := build(t, tc.module)
				for input, exp := range tc.cases {
					if act := lookup(t, index, testResolver{input: MustParseTerm(input)}); exp != act {
						t.Errorf("%s: expected %d rule(s), got %d", input, exp, act)
					}
				}
			})
		}
	})

	// A terminal reference is ranked after a converging one, so the `in` gets to
	// converge and the affixes end the path once everything else is on it. Which
	// the author wrote first does not decide it.
	t.Run("an affix and an in collection are both indexed, either order", func(t *testing.T) {
		for _, module := range []string{
			`package test
			p if {
				strings.any_prefix_match(input.path, ["/a", "/b"])
				input.x in {1, 2}
			}`,
			`package test
			p if {
				input.x in {1, 2}
				strings.any_prefix_match(input.path, ["/a", "/b"])
			}`,
		} {
			index := build(t, module)

			for _, tc := range []struct {
				input string
				exp   int
			}{
				{`{"path": "/a/z", "x": 1}`, 1},
				{`{"path": "/a/z", "x": 9}`, 0}, // the `in` prunes
				{`{"path": "/c/z", "x": 1}`, 0}, // the prefixes prune
			} {
				if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
					t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
				}
			}
		}
	})

	// One affix is a single value, so it stays on the path and the alternatives
	// that follow it are the ones that stop it.
	t.Run("a single affix is indexed alongside the alternatives", func(t *testing.T) {
		index := build(t, `package test
		p if {
			input.subject in ["alice", "bob"]
			startswith(input.path, "/v1/")
		}`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"subject": "alice", "path": "/v1/things"}`, 1},
			{`{"subject": "dave", "path": "/v1/things"}`, 0},
			{`{"subject": "alice", "path": "/v2/things"}`, 0},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})

	// The membership is the only thing the rule constrains, so there is no path
	// to continue and the alternatives stay separate children -- which rules
	// with overlapping collections share.
	t.Run("nothing below the alternatives", func(t *testing.T) {
		index := build(t, `package test
		p if input.subject in ["alice", "bob"]
		p if input.subject in ["alice", "carol"]`)

		for _, tc := range []struct {
			input string
			exp   int
		}{
			{`{"subject": "alice"}`, 2},
			{`{"subject": "bob"}`, 1},
			{`{"subject": "dave"}`, 0},
		} {
			if act := lookup(t, index, testResolver{input: MustParseTerm(tc.input)}); tc.exp != act {
				t.Errorf("%s: expected %d rule(s), got %d", tc.input, tc.exp, act)
			}
		}
	})
}

// TestBaseDocEqIndexConstantInRef covers a reference with a local bound to a
// scalar in it: it indexes as the reference with the scalar in place would.
func TestBaseDocEqIndexConstantInRef(t *testing.T) {
	data := MustParseTerm(`{
		"policy": {"p0": {"yz": "on"}, "p1": {"yz": "off"}, "p2": {"yz": "off"}},
		"groups": {"p0": {"members": {"alice": true}}, "p1": {"members": {}}, "p2": {"members": {}}}
	}`)
	input := MustParseTerm(`{"subject": "alice", "name": "p0", "x": {"p0": 1, "p1": 2, "p2": 3}}`)

	for _, tc := range []struct {
		note string
		cond string
	}{
		{note: "base data", cond: "x := \"p%d\"\n\tdata.policy[x].yz == \"on\""},
		{note: "through an alias", cond: "x := \"p%d\"\n\ty := data.policy[x]\n\ty.yz == \"on\""},
		{note: "through a chain of locals", cond: "x := \"p%d\"\n\ty := x\n\tz := y\n\tdata.policy[z].yz == \"on\""},
		{note: "input", cond: "k := \"p%d\"\n\tinput.x[k] == 1"},
		{note: "a value through a chain of locals", cond: "k := \"p%d\"\n\tj := k\n\tinput.name == j"},
		{note: "collection key", cond: "g := \"p%d\"\n\tdata.groups[g].members[input.subject]"},
	} {
		t.Run(tc.note, func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("package test\n\n")
			for i := range 3 {
				fmt.Fprintf(&sb, "allow contains %d if {\n\t"+tc.cond+"\n}\n\n", i, i)
			}

			c := NewCompiler()
			c.Compile(map[string]*Module{"test.rego": MustParseModule(sb.String())})
			if c.Failed() {
				t.Fatal(c.Errors)
			}

			res, err := c.RuleIndex(MustParseRef("data.test.allow")).Lookup(testResolver{input: input, data: data})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Rules) != 1 {
				t.Errorf("expected 1 candidate, got %d: %v", len(res.Rules), res.Rules)
			}
		})
	}
}
func TestRuleIndexMultiValueFirst(t *testing.T) {
	c := MustCompileModules(map[string]string{"test.rego": `package test

p[k] := {1} if k := "a"

p.a contains 2
`})
	index := c.RuleIndex(MustParseRef("data.test.p"))
	if index == nil {
		t.Fatal("expected an index for data.test.p")
	}

	for name, lookup := range map[string]func(ValueResolver) (*IndexResult, error){
		"lookup":    index.Lookup,
		"all rules": index.AllRules,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := lookup(testResolver{input: MustParseTerm(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			var kinds []RuleKind
			for _, r := range result.Rules {
				kinds = append(kinds, r.Head.RuleKind())
			}
			if exp := []RuleKind{MultiValue, SingleValue}; !slices.Equal(kinds, exp) {
				t.Errorf("expected rule kinds %v, got %v", exp, kinds)
			}
		})
	}
}

// TestPathSetOperations checks the set operations a lookup uses (at, meets,
// orIn, removeUnless, postings) against the same operations on plain maps.
func TestPathSetOperations(t *testing.T) {
	const universe = 640
	r := rand.New(rand.NewSource(1))
	set := func(n int) []int32 {
		seen := map[int32]bool{}
		for range n {
			seen[int32(r.Intn(universe))] = true
		}
		ids := slices.Collect(maps.Keys(seen))
		slices.Sort(ids)
		return ids
	}
	has := func(ids []int32) map[int32]bool {
		m := map[int32]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	idSetOf := func(ids []int32) *idSet {
		s := &idSet{}
		s.grow(universe)
		for _, id := range ids {
			s.or(id>>6, 1<<(uint(id)&63))
		}
		return s
	}
	members := func(s *idSet) map[int32]bool {
		m := map[int32]bool{}
		s.each(func(id int32) { m[id] = true })
		return m
	}

	// From one id to most of the universe, so that both layouts and both ways of
	// going through a pair of sets are taken.
	for _, n := range []int{0, 1, 3, 40, 300, 600} {
		for _, k := range []int{0, 1, 5, 100, 600} {
			pIDs, sIDs, kIDs := set(n), set(k), set(k)
			p, want := newPathSet(pIDs, universe/64), has(pIDs)

			for id := range int32(universe) {
				if got := p.at(id>>6)&(1<<(uint(id)&63)) != 0; got != want[id] {
					t.Fatalf("n=%d: at(%d) = %v, want %v", n, id, got, want[id])
				}
			}

			s, ss := idSetOf(sIDs), has(sIDs)
			meets := false
			for id := range ss {
				meets = meets || want[id]
			}
			if got := s.meets(&p); got != meets {
				t.Errorf("n=%d k=%d: meets = %v, want %v", n, k, got, meets)
			}

			in := idSetOf(nil)
			in.orIn(p, s)
			exp := map[int32]bool{}
			for id := range want {
				if ss[id] {
					exp[id] = true
				}
			}
			if got := members(in); !maps.Equal(got, exp) {
				t.Errorf("n=%d k=%d: orIn = %v, want %v", n, k, got, exp)
			}

			keep, kk := idSetOf(kIDs), has(kIDs)
			s.removeUnless(p, keep)
			exp = map[int32]bool{}
			for id := range ss {
				if !want[id] || kk[id] {
					exp[id] = true
				}
			}
			if got := members(s); !maps.Equal(got, exp) {
				t.Errorf("n=%d k=%d: removeUnless = %v, want %v", n, k, got, exp)
			}

			// A posting is only made where it takes less room than the ids.
			var ps postings
			if len(sIDs) > 0 {
				ps.add(sIDs, universe/64)
			}
			if len(pIDs) == 0 {
				continue
			}
			j := ps.add(pIDs, universe/64)
			if j < 0 {
				if len(pIDs) > 64 {
					t.Errorf("n=%d: no posting for %d ids", n, len(pIDs))
				}
				continue
			}
			for id := range int32(universe) {
				if got := ps.get(j).at(id>>6)&(1<<(uint(id)&63)) != 0; got != want[id] {
					t.Fatalf("n=%d: posting at(%d) = %v, want %v", n, id, got, want[id])
				}
			}
		}
	}
}
