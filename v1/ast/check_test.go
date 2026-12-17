// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/types"
	"github.com/open-policy-agent/opa/v1/util"
)

func TestCheckInference(t *testing.T) {
	builtinMap := make(map[string]*Builtin, len(BuiltinMap)+3)
	maps.Copy(builtinMap, BuiltinMap)

	// fake_builtin_1([str1,str2])
	builtinMap["fake_builtin_1"] = &Builtin{
		Name: "fake_builtin_1",
		Decl: types.NewFunction(
			nil,
			types.NewArray(
				[]types.Type{types.S, types.S}, nil,
			),
		),
	}

	// fake_builtin_2({"a":str1,"b":str2})
	builtinMap["fake_builtin_2"] = &Builtin{
		Name: "fake_builtin_2",
		Decl: types.NewFunction(
			nil,
			types.NewObject(
				[]*types.StaticProperty{
					{Key: "a", Value: types.S},
					{Key: "b", Value: types.S},
				}, nil,
			),
		),
	}

	// fake_builtin_3({str1,str2,...})
	builtinMap["fake_builtin_3"] = &Builtin{
		Name: "fake_builtin_3",
		Decl: types.NewFunction(
			nil,
			types.NewSet(types.S),
		),
	}

	tests := []struct {
		note     string
		query    string
		expected map[Var]types.Type
	}{
		{"trivial", `x = 1`, map[Var]types.Type{
			Var("x"): types.N,
		}},
		{"one-level", "y = 1; x = y", map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.N,
		}},
		{"two-level", "z = 1; y = z; x = y", map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.N,
			Var("z"): types.N,
		}},
		{"array-nested", "[x, 1] = [true, y]", map[Var]types.Type{
			Var("x"): types.B,
			Var("y"): types.N,
		}},
		{"array-transitive", "y = [[2], 1]; [[x], 1] = y", map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.NewArray(
				[]types.Type{
					types.NewArray([]types.Type{types.N}, nil),
					types.N,
				}, nil),
		}},
		{"array-embedded", `[1, "2", x] = data.foo`, map[Var]types.Type{
			Var("x"): types.A,
		}},
		{"object-nested", `{"a": "foo", "b": {"c": x}} = {"a": y, "b": {"c": 2}}`, map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.S,
		}},
		{"object-transitive", `y = {"a": "foo", "b": 2}; {"a": z, "b": x} = y`, map[Var]types.Type{
			Var("x"): types.N,
			Var("z"): types.S,
		}},
		{"object-embedded", `{"1": "2", "2": x} = data.foo`, map[Var]types.Type{
			Var("x"): types.A,
		}},
		{"object-numeric-key", `x = {1: 2}; y = 1; x[y]`, map[Var]types.Type{
			Var("x"): types.NewObject([]*types.StaticProperty{{Key: json.Number("1"), Value: types.N}}, nil),
			Var("y"): types.N,
		}},
		{"object-object-key", `x = {{{}: 1}: 1}`, map[Var]types.Type{
			Var("x"): types.NewObject(
				[]*types.StaticProperty{types.NewStaticProperty(
					map[string]any{
						"{}": json.Number("1"),
					},
					types.N,
				)},
				nil,
			),
		}},
		{"object-composite-ref-operand", `x = {{}: 1}; x[{}] = y`, map[Var]types.Type{
			Var("x"): types.NewObject(
				[]*types.StaticProperty{types.NewStaticProperty(
					map[string]any{},
					types.N,
				)},
				nil,
			),
			Var("y"): types.N,
		}},
		{"sets", `x = {1, 2}; y = {{"foo", 1}, x}`, map[Var]types.Type{
			Var("x"): types.NewSet(types.N),
			Var("y"): types.NewSet(
				types.NewAny(
					types.NewSet(
						types.NewAny(types.N, types.S),
					),
					types.NewSet(
						types.N,
					),
				),
			),
		}},
		{"sets-nested", `{"a", 1, 2} = {1,2,3}`, nil},
		{"sets-composite-ref-operand", `s = {[1, 2], [3, 4]}; s[[x, y]]`, map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.N,
			Var("s"): types.NewSet(types.NewArray([]types.Type{types.N, types.N}, nil)),
		}},
		{"empty-composites", `
				obj = {};
				arr = [];
				set = set()
				`, map[Var]types.Type{
			Var("obj"): types.NewObject(nil, nil),
			Var("arr"): types.NewArray(nil, nil),
			Var("set"): types.NewSet(nil),
		}},
		{"dynamic-composite-property", `
			k = "foo";
			obj = {k: {"deadbeef": true}};
			obj.bar = x;
			obj[i].deadbeef = y
		`, map[Var]types.Type{
			Var("x"): types.NewObject([]*types.StaticProperty{types.NewStaticProperty("deadbeef", types.B)}, nil),
			Var("y"): types.B,
		}},
		{"local-reference", `
			a = [
				1,
				{
					"foo": [
						{"bar": null},
						-1,
						{"bar": true}
					]
				},
				3];

			x = a[1].foo[_].bar`, map[Var]types.Type{
			Var("x"): types.NewAny(types.Nl, types.B),
		}},
		{"local-reference-var", `

			a = [
				{
					"a": null,
					"b": {
						"foo": {
							"c": {1,},
						},
						"bar": {
							"c": {"hello",},
						},
					},
				},
				{
					"a": null,
					"b": {
						"foo": {
							"c": {1,},
						},
						"bar": {
							"c": {true,},
						},
					},
				},
			];
			x = a[i].b[j].c[k]
			`, map[Var]types.Type{
			Var("i"): types.N,
			Var("j"): types.S,
			Var("k"): types.NewAny(types.S, types.N, types.B),
			Var("x"): types.NewAny(types.S, types.N, types.B),
		}},
		{"local-reference-var-empty-composites", `
			a = [[], {}];
			a[_][i]
		`, map[Var]types.Type{
			// Neither [] nor {} has keys to enumerate, so the only key type
			// left to infer is the array's.
			Var("i"): types.N,
		}},
		{"local-reference-nested", `
			a = [["foo"], 0, {"bar": "baz"}, 2];
			b = [0,1,2,3];
			a[b[_]][k] = v
			`, map[Var]types.Type{
			Var("k"): types.NewAny(types.S, types.N),
		}},
		{"simple-built-in", "plus(1,2,x)", map[Var]types.Type{
			Var("x"): types.N,
		}},
		{"simple-built-in-exists", "plus(1,2,x); plus(x,2,y)", map[Var]types.Type{
			Var("x"): types.N,
			Var("y"): types.N,
		}},
		{"array-builtin", `fake_builtin_1([x,"foo"])`, map[Var]types.Type{
			Var("x"): types.S,
		}},
		{"object-builtin", `fake_builtin_2({"a": "foo", "b": x})`, map[Var]types.Type{
			Var("x"): types.S,
		}},
		{"set-builtin", `fake_builtin_3({"foo", x})`, map[Var]types.Type{
			Var("x"): types.S,
		}},
		{"array-comprehension-ref-closure", `a = [1,"foo",3]; x = [ i | a[_] = i ]`, map[Var]types.Type{
			Var("x"): types.NewArray(nil, types.NewAny(types.N, types.S)),
		}},
		{"array-comprehension-var-closure", `x = 1; y = [ i | x = i ]`, map[Var]types.Type{
			Var("y"): types.NewArray(nil, types.N),
		}},
		{"dynamic-object-value", `q = {"a": "b", "c": "d"}; {k: [v]} = {k: [q[k]]}`, map[Var]types.Type{
			Var("k"): types.S,
			Var("v"): types.A,
		}},
		{
			note:  "type unioning: arrays",
			query: `x = [[1], ["foo"]]; x[_] = [y]`,
			expected: map[Var]types.Type{
				Var("y"): types.NewAny(
					types.N, types.S,
				),
			},
		},
		{
			note:  "type unioning: sets",
			query: `x = {[1], ["foo"]}; x[[y]]`,
			expected: map[Var]types.Type{
				Var("y"): types.NewAny(
					types.N, types.S,
				),
			},
		},
		{
			note:  "type unioning: object values",
			query: `x = {"a": [1], "b": ["foo"]}; x[_] = [y]`,
			expected: map[Var]types.Type{
				Var("y"): types.NewAny(
					types.N, types.S,
				),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			body := MustParseBody(tc.query)
			checker := newTypeChecker()
			env := checker.Env(builtinMap)
			env, err := checker.CheckBody(env, body)
			if len(err) != 0 {
				t.Fatalf("Unexpected error: %v", err)
			}
			for k, tpe := range tc.expected {
				result := env.Get(k)
				if tpe == nil {
					if result != nil {
						t.Errorf("Expected %v type to be unset but got: %v", k, result)
					}
				} else {
					if result == nil {
						t.Errorf("Expected to infer %v => %v but got nil", k, tpe)
					} else if types.Compare(tpe, result) != 0 {
						t.Errorf("Expected to infer %v => %v but got %v", k, tpe, result)
					}
				}
			}
		})
	}
}

func TestCheckInferenceRecursiveTypes(t *testing.T) {
	// Build a recursive object type: object{foo: Recursive -> self, bar: number}
	recObj := types.NewObject([]*types.StaticProperty{
		types.NewStaticProperty("foo", nil),
		types.NewStaticProperty("bar", types.N),
	}, nil)
	recObjType := types.NewRecursive("#/$defs/obj", recObj)
	// NewObject sorts by key: index 0 = "bar", index 1 = "foo"
	recObj.StaticProperties()[1].Value = recObjType

	// Build a recursive array type: array[Recursive -> self]
	recArrType := types.NewRecursive("#/$defs/arr", nil)
	recArr := types.NewArray(nil, recArrType)
	recArrType.SetType(recArr)

	tests := []struct {
		note     string
		query    string
		expected map[Var]types.Type
	}{
		{
			note:  "object unify against recursive object",
			query: `{"foo": x, "bar": y} = data.rec_obj`,
			expected: map[Var]types.Type{
				Var("x"): recObjType,
				Var("y"): types.N,
			},
		},
		{
			note:  "array unify against recursive array",
			query: `[x] = data.rec_arr`,
			expected: map[Var]types.Type{
				Var("x"): recArrType,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			body := MustParseBody(tc.query)
			checker := newTypeChecker()
			env := checker.Env(BuiltinMap)

			// Inject recursive types into the environment for data.rec_obj and data.rec_arr
			env.tree.Put(MustParseRef("data.rec_obj"), recObjType)
			env.tree.Put(MustParseRef("data.rec_arr"), recArrType)

			env, err := checker.CheckBody(env, body)
			if len(err) != 0 {
				t.Fatalf("Unexpected error: %v", err)
			}
			for k, tpe := range tc.expected {
				result := env.GetByValue(k)
				if tpe == nil {
					if result != nil {
						t.Errorf("Expected %v type to be unset but got: %v", k, result)
					}
				} else {
					if result == nil {
						t.Errorf("Expected to infer %v => %v but got nil", k, tpe)
					} else if types.Compare(tpe, result) != 0 {
						t.Errorf("Expected to infer %v => %v but got %v", k, tpe, result)
					}
				}
			}
		})
	}
}

func TestCheckInferenceRules(t *testing.T) {

	// Rules must have refs resolved, safe ordering, etc. Each pair is a
	// (package path, rule) tuple. The test constructs the Rule objects to
	// run the inference on from these inputs.
	ruleset1 := [][2]string{
		{`a`, `trivial = true { true }`},
		{`a`, `complete = [{"foo": x}] { x = 1 }`},
		{`a`, `partialset[{"foo": x}] { y = "bar"; x = y }`},
		{`a`, `partialobj[x] = {"foo": y} { y = "bar"; x = y }`},
		{`b`, `trivial_ref = x { x = data.a.trivial }`},
		{`b`, `transitive_ref = [x] { y = data.b.trivial_ref; x = y }`},
		{`c`, `else_kw = null { false } else = 100 { true } else = "foo" { true }`},
		{`iteration`, `arr = [[1], ["two"], {"x": true}, ["four"]] { true }`},
		{`iteration`, `values[x] { data.iteration.arr[_][_] = x } `},
		{`iteration`, `keys[i] { data.iteration.arr[_][i] = _ } `},
		{`disjunction`, `partialset[1] { true }`},
		{`disjunction`, `partialset[x] { x = "foo" }`},
		{`disjunction`, `partialset[3] { true }`},
		{`disjunction`, `partialobj[x] = y { y = "bar"; x = "foo" }`},
		{`disjunction`, `partialobj[x] = y { y = 100; x = "foo" }`},
		{`disjunction`, `complete = 1 { true }`},
		{`disjunction`, `complete = x { x = "foo" }`},
		{`prefix.a.b.c`, `d = true { true }`},
		{`prefix.i.j.k`, `p = 1 { true }`},
		{`prefix.i.j.k`, `p = "foo" { true }`},
		{`default_rule`, `default x = 1`},
		{`default_rule`, `x = "foo" { true }`},
		{`unknown_type`, `p = [x] { x = data.deadbeef }`},
		{`nested_ref`, `inner = {"a": 0, "b": "1"} { true }`},
		{`nested_ref`, `middle = [[1, true], ["foo", false]] { true }`},
		{`nested_ref`, `p = x { data.nested_ref.middle[data.nested_ref.inner.a][0] = x }`},
		{`number_key`, `q[x] = y { a = ["a", "b"]; y = a[x] }`},
		{`non_leaf`, `p[x] { data.prefix.i[x][_] }`},
	}
	ruleset2 := [][2]string{
		{`ref_rule_single`, `p.q.r { true }`},
		{`ref_rule_single_with_number_key`, `p.q[3] { true }`},
		{`ref_regression_array_key`,
			`walker[[p, v]] = o { l = input; walk(l, k); [p, v] = k; o = {} }`},
		{`overlap`, `p.q[r] = y { x = ["a", "b"]; y = x[r] }`},
		{`overlap`, `p.q.r = false { true }`},
		{`overlap`, `p.q.r = "false" { true }`},
		{`overlap`, `p.q[42] = 1337 { true }`},
		{`overlap`, `p.q2.a = input.a { true }`},
		{`overlap`, `p.q2[56] = input.a { true }`},
	}
	ruleset3 := [][2]string{
		{`simple`, `p.q[r][s] = 42 { x = ["a", "b"]; r = x[s] }`},
		{`mixed`, `p.q[r].s[t] = 42 { x = ["a", "b"]; r = x[t] }`},
		{`overrides`, `p.q[r] = "foo" { x = ["a", "b"]; r = x[_] }`},
		{`overrides`, `p.q.r[s] = 42 { x = ["a", "b"]; x[s] }`},
		{`overrides`, `p.q[r].s = true { x = [true, false]; r = x[_] }`},
		{`overrides_static`, `p.q[r].a = "foo" { r = "bar"; s = "baz" }`},
		{`overrides_static`, `p.q[r].b = 42 { r = "bar" }`},
		{`overrides_static`, `p.q[r].c = true { r = "bar" }`},
	}

	tests := []struct {
		note     string
		rules    [][2]string
		ref      string
		expected types.Type
	}{
		{"trivial", ruleset1, `data.a.trivial`, types.B},

		{"complete-doc", ruleset1, `data.a.complete`, types.NewArray(
			[]types.Type{types.NewObject(
				[]*types.StaticProperty{{
					Key: "foo", Value: types.N,
				}},
				nil,
			)},
			nil,
		)},

		{"complete-doc-suffix", ruleset1, `data.a.complete[0].foo`, types.N},

		{"else-kw", ruleset1, "data.c.else_kw", types.NewAny(types.Nl, types.N, types.S)},

		{"partial-set-doc", ruleset1, `data.a.partialset`, types.NewSet(
			types.NewObject(
				[]*types.StaticProperty{{
					Key: "foo", Value: types.S,
				}},
				nil,
			),
		)},

		{"partial-object-doc", ruleset1, "data.a.partialobj", types.NewObject(
			nil,
			types.NewDynamicProperty(types.S, types.NewObject(
				[]*types.StaticProperty{{
					Key: "foo", Value: types.S,
				}},
				nil,
			)),
		)},

		{"partial-object-doc-suffix", ruleset1, `data.a.partialobj.somekey.foo`, types.S},

		{"partial-object-doc-number-suffix", ruleset1, "data.number_key.q[1]", types.S},

		{"iteration", ruleset1, "data.iteration.values", types.NewSet(
			types.NewAny(
				types.S,
				types.N,
				types.B),
		)},

		{"iteration-keys", ruleset1, "data.iteration.keys", types.NewSet(
			types.NewAny(
				types.S,
				types.N,
			),
		)},

		{"disj-complete-doc", ruleset1, "data.disjunction.complete", types.NewAny(
			types.S,
			types.N,
		)},

		{"disj-partial-set-doc", ruleset1, "data.disjunction.partialset", types.NewSet(
			types.NewAny(
				types.S,
				types.N),
		)},

		{"disj-partial-obj-doc", ruleset1, "data.disjunction.partialobj", types.NewObject(
			nil,
			types.NewDynamicProperty(types.S, types.NewAny(types.S, types.N)),
		)},

		{"ref", ruleset1, "data.b.trivial_ref", types.B},

		{"ref-transitive", ruleset1, "data.b.transitive_ref", types.NewArray(
			[]types.Type{
				types.B,
			},
			nil,
		)},

		{"prefix", ruleset1, `data.prefix.a.b`, types.NewObject(
			[]*types.StaticProperty{{
				Key: "c", Value: types.NewObject(
					[]*types.StaticProperty{{Key: "d", Value: types.B}},
					types.NewDynamicProperty(types.S, types.A),
				),
			}},
			types.NewDynamicProperty(types.S, types.A),
		)},

		// Check that prefixes that iterate fallback to any.
		{"prefix-iter", ruleset1, `data.prefix.i.j[k]`, types.A},

		// Check that iteration targeting a rule (but nonetheless prefixed) falls back to any.
		{"prefix-iter-2", ruleset1, `data.prefix.i.j[k].p`, types.A},

		{"default-rule", ruleset1, "data.default_rule.x", types.NewAny(
			types.S,
			types.N,
		)},

		{"unknown-type", ruleset1, "data.unknown_type.p", types.NewArray(
			[]types.Type{
				types.A,
			},
			nil,
		)},

		{"nested-ref", ruleset1, "data.nested_ref.p", types.NewAny(
			types.S,
			types.N,
		)},

		{"non-leaf", ruleset1, "data.non_leaf.p", types.NewSet(
			types.S,
		)},

		{"ref-rules single value, full ref", ruleset2, "data.ref_rule_single.p.q.r", types.B},
		{"ref-rules single value, prefix", ruleset2, "data.ref_rule_single.p",
			types.NewObject(
				[]*types.StaticProperty{{
					Key: "q", Value: types.NewObject(
						[]*types.StaticProperty{{Key: "r", Value: types.B}},
						types.NewDynamicProperty(types.S, types.A),
					),
				}},
				types.NewDynamicProperty(types.S, types.A),
			)},

		{"ref-rules single value, number key, full ref", ruleset2, "data.ref_rule_single_with_number_key.p.q[3]", types.B},
		{"ref-rules single value, number key, prefix", ruleset2, "data.ref_rule_single_with_number_key.p",
			types.NewObject(
				[]*types.StaticProperty{{
					Key: "q", Value: types.NewObject(
						[]*types.StaticProperty{{Key: json.Number("3"), Value: types.B}},
						types.NewDynamicProperty(types.S, types.A),
					),
				}},
				types.NewDynamicProperty(types.S, types.A),
			)},

		{"ref_regression_array_key", ruleset2, "data.ref_regression_array_key.walker",
			types.NewObject(
				nil,
				types.NewDynamicProperty(types.NewArray([]types.Type{types.NewArray(types.NewAny(), types.A), types.A}, nil),
					types.NewObject(nil, nil)),
			)},
		{
			note:     "ref-rules single value, full ref to known leaf",
			rules:    ruleset2,
			ref:      "data.overlap.p.q.r",
			expected: types.NewAny(types.B, types.S),
		},
		{
			note:     "ref-rules single value, full ref to known leaf (same key type as dynamic, different value type)",
			rules:    ruleset2,
			ref:      "data.overlap.p.q[42]",
			expected: types.N,
		},
		{
			note:     "ref-rules single value, full ref to known leaf (any type)",
			rules:    ruleset2,
			ref:      "data.overlap.p.q2.a",
			expected: types.A,
		},
		{
			note:     "ref-rules single value, full ref to known leaf (same key type as dynamic, any type)",
			rules:    ruleset2,
			ref:      "data.overlap.p.q2[56]",
			expected: types.A,
		},
		{
			note:     "ref-rules single value, full ref to dynamic leaf",
			rules:    ruleset2,
			ref:      "data.overlap.p.q[1]",
			expected: types.Any{types.B, types.N, types.S}, // key type cannot be tied to specific dynamic value type, so we get all of them
		},
		{
			note:  "ref-rules single value, prefix ref to partial object root",
			rules: ruleset2,
			ref:   "data.overlap.p.q",
			expected: types.NewObject(
				nil,
				types.NewDynamicProperty(types.Any{types.N, types.S}, types.Any{types.B, types.N, types.S}),
			),
		},
		{
			note:  "general ref-rules, only vars in obj-path, complete obj access",
			rules: ruleset3,
			ref:   "data.simple.p.q",
			expected: types.NewObject(
				[]*types.StaticProperty{},
				types.NewDynamicProperty(types.S,
					types.NewObject(
						[]*types.StaticProperty{},
						types.NewDynamicProperty(types.N, types.N),
					),
				),
			),
		},
		{
			note:  "general ref-rules, only vars in obj-path, intermediate obj access",
			rules: ruleset3,
			ref:   "data.simple.p.q.b",
			expected: types.NewObject(
				[]*types.StaticProperty{},
				types.NewDynamicProperty(types.N, types.N),
			),
		},
		{
			note:     "general ref-rules, only vars in obj-path, leaf access",
			rules:    ruleset3,
			ref:      "data.simple.p.q.b[1]",
			expected: types.N,
		},
		{
			note:  "general ref-rules, vars and constants in obj-path, complete obj access",
			rules: ruleset3,
			ref:   "data.mixed.p.q",
			expected: types.NewObject(
				[]*types.StaticProperty{},
				types.NewDynamicProperty(types.S,
					types.NewObject(nil,
						types.NewDynamicProperty(types.S, types.NewObject(nil,
							types.NewDynamicProperty(types.N, types.N))),
					),
				),
			),
		},
		{
			note:  "general ref-rules, key overrides, complete obj access",
			rules: ruleset3,
			ref:   "data.overrides.p.q",
			expected: types.NewObject(nil, types.NewDynamicProperty(
				types.Or(types.B, types.S),
				types.Any{
					types.S,
					types.NewObject(nil, types.NewDynamicProperty(types.N, types.N)),
					types.NewObject(nil, types.NewDynamicProperty(
						types.Any{types.N, types.S},
						types.Any{types.B, types.N})),
				},
			),
			),
		},
		{
			note:     "general ref-rules, key overrides, nested obj access",
			rules:    ruleset3,
			ref:      "data.overrides.p.q.r",
			expected: types.NewObject(nil, types.NewDynamicProperty(types.N, types.N)),
		},
		{
			note:  "general ref-rules, multiple static key overrides, complete obj access",
			rules: ruleset3,
			ref:   "data.overrides_static.p.q",
			expected: types.NewObject(
				[]*types.StaticProperty{},
				types.NewDynamicProperty(types.S,
					types.NewObject(
						nil,
						types.NewDynamicProperty(types.S, types.Any{types.B, types.N, types.S}),
					),
				),
			),
		},
		{
			note:  "general ref-rules, multiple static key overrides, intermediate obj access",
			rules: ruleset3,
			ref:   "data.overrides_static.p.q.foo",
			expected: types.NewObject(nil,
				types.NewDynamicProperty(types.S, types.Any{types.B, types.N, types.S}),
			),
		},
		{
			note:     "general ref-rules, multiple static key overrides, leaf access (a)",
			rules:    ruleset3,
			ref:      "data.overrides_static.p.q.foo.a",
			expected: types.Any{types.B, types.N, types.S}, // Dynamically build object types don't have static properties, so even though we "know" the 'a' key has a string value, we've lost this information.
		},
		{
			note:     "general ref-rules, multiple static key overrides, leaf access (b)",
			rules:    ruleset3,
			ref:      "data.overrides_static.p.q.bar.b",
			expected: types.Any{types.B, types.N, types.S},
		},
		{
			note:     "general ref-rules, multiple static key overrides, leaf access (c)",
			rules:    ruleset3,
			ref:      "data.overrides_static.p.q.baz.c",
			expected: types.Any{types.B, types.N, types.S},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			var elems []util.T

			// Convert test rules into rule slice for call.
			for i := range tc.rules {
				pkg := MustParsePackage(`package ` + tc.rules[i][0])
				rule := MustParseRule(tc.rules[i][1])
				module := &Module{
					Package: pkg,
					Rules:   []*Rule{rule},
				}
				rule.Module = module
				elems = append(elems, rule)
				for next := rule.Else; next != nil; next = next.Else {
					next.Module = module
					elems = append(elems, next)
				}
			}

			ref := MustParseRef(tc.ref)
			checker := newTypeChecker()
			env, err := checker.CheckTypes(newTypeChecker().Env(map[string]*Builtin{"walk": BuiltinMap["walk"]}), elems, nil)

			if err != nil {
				t.Fatalf("Unexpected error %v:", err)
			}

			result := env.Get(ref)
			if tc.expected == nil {
				if result != nil {
					t.Errorf("Expected %v type to be unset but got: %v", ref, result)
				}
			} else {
				if result == nil {
					t.Errorf("Expected to infer %v => %v but got nil", ref, tc.expected)
				} else if types.Compare(tc.expected, result) != 0 {
					t.Errorf("Expected to infer %v => %v but got %v", ref, tc.expected, result)
				}
			}
		})
	}

}

func TestCheckInferenceOverlapWithRules(t *testing.T) {
	ruleset1 := [][2]string{
		{`prefix.i.j.k`, `p = 1 { true }`},
		{`prefix.i.j.k`, `p = "foo" { true }`},
	}
	tests := []struct {
		note     string
		rules    [][2]string
		ref      string
		expected types.Type // ref's type
		query    string
		extra    map[Var]types.Type
	}{
		{
			note:     "non-leaf, extra vars",
			rules:    ruleset1,
			ref:      "data.prefix.i.j[k]",
			expected: types.A,
			query:    "data.prefix.i.j[k][b]",
			extra: map[Var]types.Type{
				Var("k"): types.S,
				Var("b"): types.S,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			var elems []util.T

			// Convert test rules into rule slice for "warmup" call.
			for i := range tc.rules {
				pkg := MustParsePackage(`package ` + tc.rules[i][0])
				rule := MustParseRule(tc.rules[i][1])
				module := &Module{
					Package: pkg,
					Rules:   []*Rule{rule},
				}
				rule.Module = module
				elems = append(elems, rule)
				for next := rule.Else; next != nil; next = next.Else {
					next.Module = module
					elems = append(elems, next)
				}
			}

			ref := MustParseRef(tc.ref)
			checker := newTypeChecker()
			env, err := checker.CheckTypes(nil, elems, nil)
			if err != nil {
				t.Fatalf("Unexpected error %v:", err)
			}

			result := env.Get(ref)
			if tc.expected == nil {
				if result != nil {
					t.Errorf("Expected %v type to be unset but got: %v", ref, result)
				}
			} else {
				if result == nil {
					t.Errorf("Expected to infer %v => %v but got nil", ref, tc.expected)
				} else if types.Compare(tc.expected, result) != 0 {
					t.Errorf("Expected to infer %v => %v but got %v", ref, tc.expected, result)
				}
			}

			body := MustParseBody(tc.query)
			env, err = checker.CheckBody(env, body)
			if len(err) != 0 {
				t.Fatalf("Unexpected error: %v", err)
			}
			for ex, exp := range tc.extra {
				act := env.Get(ex)
				if types.Compare(act, exp) != 0 {
					t.Errorf("Expected to infer extra %v => %v but got %v", ex, exp, act)
				}
			}
		})
	}
}

func TestCheckErrorSuppression(t *testing.T) {

	query := `arr = [1,2,3]; arr[0].deadbeef = 1`

	_, errs := newTypeChecker().CheckBody(nil, MustParseBody(query))
	if len(errs) != 1 {
		t.Fatalf("Expected exactly one error but got: %v", errs)
	}

	_, ok := errs[0].Details.(*RefErrUnsupportedDetail)
	if !ok {
		t.Fatalf("Expected ref error but got: %v", errs)
	}

	query = `_ = [true | count(1)]`

	_, errs = newTypeChecker().CheckBody(newTypeChecker().Env(BuiltinMap), MustParseBody(query))
	if len(errs) != 1 {
		t.Fatalf("Expected exactly one error but got: %v", errs)
	}

	_, ok = errs[0].Details.(*ArgErrDetail)
	if !ok {
		t.Fatalf("Expected arg error but got: %v", errs)
	}

}

func TestCheckBadCardinality(t *testing.T) {
	tests := []struct {
		body string
		exp  []types.Type
	}{
		{
			body: "plus(1)",
			exp:  []types.Type{types.N},
		},
		{
			body: "plus(1, 2, 3, 4)",
			exp:  []types.Type{types.N, types.N, types.N, types.N},
		},
	}
	for _, test := range tests {
		body := MustParseBody(test.body)
		tc := newTypeChecker()
		env := tc.Env(BuiltinMap)
		_, err := tc.CheckBody(env, body)
		if len(err) != 1 || err[0].Code != TypeErr {
			t.Fatalf("Expected 1 type error from %v but got: %v", body, err)
		}
		detail, ok := err[0].Details.(*ArgErrDetail)
		if !ok {
			t.Fatalf("Expected argument error details but got: %v", err)
		}
		if len(test.exp) != len(detail.Have) {
			t.Fatalf("Expected arg types %v but got: %v", test.exp, detail.Have)
		}
		for i := range test.exp {
			if types.Compare(test.exp[i], detail.Have[i]) != 0 {
				t.Fatalf("Expected types for %v to be %v but got: %v", body[0], test.exp, detail.Have)
			}
		}
	}
}

func TestCheckMatchErrors(t *testing.T) {
	tests := []struct {
		note  string
		query string
	}{
		{"null", "null = true"},
		{"boolean", "true = null"},
		{"number", "1 = null"},
		{"string", `"hello" = null`},
		{"array", "[1,2,3] = null"},
		{"array-nested", `[1,2,3] = [1,2,"3"]`},
		{"array-nested-2", `[1,2] = [1,2,3]`},
		{"array-dynamic", `[ true | true ] = [x | a = [1, "foo"]; x = a[_]]`},
		{"object", `{"a": 1, "b": 2} = null`},
		{"object-nested", `{"a": 1, "b": "2"} = {"a": 1, "b": 2}`},
		{"object-nested-2", `{"a": 1} = {"a": 1, "b": "2"}`},
		{"set", "{1,2,3} = null"},
		{"any", `x = ["str", 1]; x[_] = null`},
		{"member-array", `"a" in [1, 2]`},
		{"member-array-nested", `[1, "a"] in [[1, 2]]`},
		{"member-set", `"a" in {1, 2}`},
		{"member-object", `"a" in {"x": 1}`},
		{"member-call", `"a" in numbers.range(1, 5)`},
		{"member-result-captured", `x = "a" in [1, 2]; x`},
		{"member-with-key-key", `"a", 1 in [1, 2]`},
		{"member-with-key-value", `0, "a" in [1, 2]`},
		{"member-with-key-object-key", `1, 1 in {"x": 1}`},
	}
	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			body := MustParseBody(tc.query)
			checker := newTypeChecker()
			_, err := checker.CheckBody(nil, body)
			if len(err) != 1 {
				t.Fatalf("Expected exactly one error from %v, but got:\n%v", body, err)
			}
		})
	}
}

func TestCheckBuiltinErrors(t *testing.T) {
	builtinMap := make(map[string]*Builtin, len(BuiltinMap)+3)
	maps.Copy(builtinMap, BuiltinMap)

	builtinMap["fake_builtin_2"] = &Builtin{
		Name: "fake_builtin_2",
		Decl: types.NewFunction(
			types.Args(
				types.NewAny(types.NewObject(
					[]*types.StaticProperty{
						{Key: "a", Value: types.S},
						{Key: "b", Value: types.S},
					}, nil),
				),
			),
			types.NewObject(
				[]*types.StaticProperty{
					{Key: "b", Value: types.S},
					{Key: "c", Value: types.S},
				}, nil,
			),
		),
	}

	tests := []struct {
		note  string
		query string
	}{
		{"trivial", "plus(true, 1, x)"},
		{"refs", "x = [null]; plus(x[0], 1, y)"},
		{"array comprehensions", `sum([null | true], x)`},
		{"arrays-any", `sum([1,2,"3",4], x)`},
		{"arrays-bad-input", `contains([1,2,3], "x")`},
		{"objects-any", `fake_builtin_2({"a": a, "c": c})`},
		{"objects-bad-input", `sum({"a": 1, "b": 2}, x)`},
		{"sets-any", `sum({1,2,"3",4}, x)`},
		{"virtual-ref", `plus(data.test.p, data.coffee, 0)`},
	}

	env := newTestEnv([]string{
		`p = "foo" { true }`,
		`f(x) = x { true }`,
	}, builtinMap)

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			body := MustParseBody(tc.query)
			checker := newTypeChecker()
			_, err := checker.CheckBody(env, body)
			if len(err) != 1 {
				t.Fatalf("Expected exactly one error from %v but got:\n%v", body, err)
			}
		})
	}
}

func TestVoidBuiltins(t *testing.T) {
	builtinMap := make(map[string]*Builtin, len(BuiltinMap)+1)
	maps.Copy(builtinMap, BuiltinMap)

	// Void builtin is used in test cases.
	builtinMap["fake_void_builtin"] = &Builtin{
		Name: "fake_void_builtin",
		Decl: types.NewFunction(
			types.Args(types.N),
			nil,
		),
	}

	tests := []struct {
		query   string
		wantErr bool
	}{
		{"fake_void_builtin(1)", false},
		{"fake_void_builtin()", true},
		{"fake_void_builtin(1,2)", true},
		{"fake_void_builtin(true)", true},
	}

	for _, tc := range tests {
		body := MustParseBody(tc.query)
		checker := newTypeChecker()
		_, errs := checker.CheckBody(newTestEnv(nil, builtinMap), body)
		if len(errs) != 0 && !tc.wantErr {
			t.Fatal(errs)
		} else if len(errs) == 0 && tc.wantErr {
			t.Fatal("Expected error")
		}
	}
}

func TestVariadicBuiltins(t *testing.T) {

	// Ensure type checking allows variadic arguments.
	env := newTypeChecker().Env(map[string]*Builtin{
		"println": {
			Name: "println",
			Decl: types.NewVariadicFunction([]types.Type{}, types.A, nil),
		},
	})

	_, errs := newTypeChecker().CheckBody(env, MustParseBody(`println("hello", "world")`))
	if len(errs) != 0 {
		t.Fatal(errs)
	}

	// Test error checking on positional arguments on a variadic function.
	env = newTypeChecker().Env(map[string]*Builtin{
		"println": {
			Name: "println",
			Decl: types.NewVariadicFunction([]types.Type{types.N}, types.A, nil),
		},
	})

	_, errs = newTypeChecker().CheckBody(env, MustParseBody(`println("hello", 7)`))
	if len(errs) != 1 {
		t.Fatal("expected one error but got:", errs)
	}

	detail := errs[0].Details.(*ArgErrDetail)

	if len(detail.Have) != 2 || len(detail.Want.Args) != 1 || types.Compare(detail.Want.Args[0], types.N) != 0 {
		t.Fatal("unexpected detail:", detail)
	}

	// Test error checking on variadic arguments.
	env = newTypeChecker().Env(map[string]*Builtin{
		"println": {
			Name: "println",
			Decl: types.NewVariadicFunction([]types.Type{types.N}, types.N, nil),
		},
	})

	_, errs = newTypeChecker().CheckBody(env, MustParseBody(`println(7, "world")`))
	if len(errs) != 1 {
		t.Fatal("expected one error but got:", errs)
	}

	detail = errs[0].Details.(*ArgErrDetail)

	if len(detail.Have) != 2 || len(detail.Want.Args) != 1 || types.Compare(detail.Want.Args[0], types.N) != 0 || types.Compare(detail.Want.Variadic, types.N) != 0 {
		t.Fatal("unexpected detail:", detail)
	}

}

func TestCheckRefErrUnsupported(t *testing.T) {

	query := `arr = [[1,2],[3,4]]; arr[1][0].deadbeef`

	_, errs := newTypeChecker().CheckBody(nil, MustParseBody(query))
	if len(errs) != 1 {
		t.Fatalf("Expected exactly one error but got: %v", errs)
	}

	details, ok := errs[0].Details.(*RefErrUnsupportedDetail)
	if !ok {
		t.Fatalf("Expected ref err unsupported but got: %v", errs)
	}

	wantRef := MustParseRef(`arr[1][0].deadbeef`)
	wantPos := 2
	wantHave := types.N

	if !wantRef.Equal(details.Ref) ||
		wantPos != details.Pos ||
		types.Compare(wantHave, details.Have) != 0 {
		t.Fatalf("Expected (%v, %v, %v) but got: (%v, %v, %v)", wantRef, wantPos, wantHave, details.Ref, details.Pos, details.Have)
	}

}

func TestCheckRefErrInvalid(t *testing.T) {
	env := newTestEnv([]string{
		`p { true }`,
		`q = {"foo": 1, "bar": 2} { true }`,
		`a.b.c[3] = x { x = {"x": {"y": 2}} }`,
	}, BuiltinMap)

	tests := []struct {
		note  string
		query string
		ref   string
		pos   int
		have  types.Type
		want  types.Type
		oneOf []Value
	}{
		{
			note:  "bad non-leaf var",
			query: `x = 1; data.test[x]`,
			ref:   `data.test[x]`,
			pos:   2,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("a"), String("p"), String("q")},
		},
		{
			note:  "bad non-leaf ref",
			query: `arr = [1]; data.test[arr[0]]`,
			ref:   `data.test[arr[0]]`,
			pos:   2,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("a"), String("p"), String("q")},
		},
		{
			note:  "bad leaf ref",
			query: `arr = [1]; data.test.q[arr[0]]`,
			ref:   `data.test.q[arr[0]]`,
			pos:   3,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("bar"), String("foo")},
		},
		{
			note:  "bad ref hitting last term",
			query: `x = true; data.test.a.b.c[x][_]`,
			ref:   `data.test.a.b.c[x][_]`,
			pos:   5,
			have:  types.B,
			want:  types.Any{types.N, types.S},
			oneOf: []Value{Number("3")},
		},
		{
			note:  "bad ref hitting dynamic part",
			query: `s = true; data.test.a.b.c[3].x[s][_] = _`,
			ref:   `data.test.a.b.c[3].x[s][_]`,
			pos:   7,
			have:  types.B,
			want:  types.S,
			oneOf: []Value{String("y")},
		},
		{
			note:  "bad leaf var",
			query: `x = 1; data.test.q[x]`,
			ref:   `data.test.q[x]`,
			pos:   3,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("bar"), String("foo")},
		},
		{
			note:  "bad array index value",
			query: "arr = [[1,2],[3],[4]]; arr[0].dead.beef = x",
			ref:   "arr[0].dead.beef",
			pos:   2,
			want:  types.N,
		},
		{
			note:  "bad set element value",
			query: `s = {{1,2},{3,4}}; x = {1,2}; s[x].deadbeef`,
			ref:   "s[x].deadbeef",
			pos:   2,
			want:  types.N,
		},
		{
			note:  "bad object key value",
			query: `arr = [{"a": 1, "c": 3}, {"b": 2}]; arr[0].b`,
			ref:   "arr[0].b",
			pos:   2,
			want:  types.S,
			oneOf: []Value{String("a"), String("c")},
		},
		{
			// NOTE(sr): Thins one and the next are special: it cannot work with ref heads, either, since we need at
			// least ONE string term after data.test: a module needs a package line, and the shortest head ref
			// possible is thus data.x.y.
			note:  "bad non-leaf value",
			query: `data.test[1]`,
			ref:   "data.test[1]",
			pos:   2,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("a"), String("p"), String("q")},
		},
		{
			note:  "bad non-leaf value (package)", // See note above ^^
			query: `data[1]`,
			ref:   "data[1]",
			pos:   1,
			have:  types.N,
			want:  types.S,
			oneOf: []Value{String("test")},
		},
		{
			note:  "composite ref operand",
			query: `data.test.q[[1, 2]]`,
			ref:   "data.test.q[[1, 2]]",
			pos:   3,
			have:  types.NewArray([]types.Type{types.N, types.N}, nil),
			want:  types.S,
		},
		{
			note:  "composite ref type error 1",
			query: `a = {[1], [2], [3]}; a[["foo"]]`,
			ref:   `a[["foo"]]`,
			pos:   1,
			have:  types.NewArray([]types.Type{types.S}, nil),
			want:  types.NewArray([]types.Type{types.N}, nil),
		},
		{
			note:  "composite ref type error 2",
			query: `a = {{"a": 2}}; a[{"a": "foo"}]`,
			ref:   `a[{"a": "foo"}]`,
			pos:   1,
			have:  types.NewObject([]*types.StaticProperty{types.NewStaticProperty("a", types.S)}, nil),
			want:  types.NewObject([]*types.StaticProperty{types.NewStaticProperty("a", types.N)}, nil),
		},
		{
			note:  "composite ref type error 3 - array",
			query: `a = [1,2,3]; a[{}] = b`,
			ref:   `a[{}]`,
			pos:   1,
			have:  types.NewObject(nil, nil),
			want:  types.N,
		},
		{
			note:  "missing key of empty object",
			query: `obj = {}; obj.bar`,
			ref:   `obj.bar`,
			pos:   1,
		},
		{
			note:  "missing key of empty object, null operand",
			query: `obj = {}; obj[null]`,
			ref:   `obj[null]`,
			pos:   1,
		},
		{
			note:  "missing key of empty object, boolean operand",
			query: `obj = {}; obj[true]`,
			ref:   `obj[true]`,
			pos:   1,
		},
		{
			note:  "out of range index of empty array",
			query: `arr = []; arr[0]`,
			ref:   `arr[0]`,
			pos:   1,
		},
		{
			note:  "member of empty set",
			query: `s = set(); s.foo`,
			ref:   `s.foo`,
			pos:   1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {

			_, errs := newTypeChecker().CheckBody(env, MustParseBody(tc.query))
			if len(errs) != 1 {
				t.Fatalf("Expected exactly one error but got: %v", errs)
			}

			details, ok := errs[0].Details.(*RefErrInvalidDetail)
			if !ok {
				t.Fatalf("Expected ref error invalid but got: %v", errs)
			}

			wantRef := MustParseRef(tc.ref)

			if details.Pos != tc.pos ||
				!details.Ref.Equal(wantRef) ||
				types.Compare(details.Want, tc.want) != 0 ||
				types.Compare(details.Have, tc.have) != 0 ||
				!slices.EqualFunc(details.OneOf, tc.oneOf, ValueEqual) {
				t.Fatalf("Expected (%v, %v, %v, %v, %v) but got: (%v, %v, %v, %v, %v)", wantRef, tc.pos, tc.have, tc.want, tc.oneOf, details.Ref, details.Pos, details.Have, details.Want, details.OneOf)
			}
		})
	}
}

func TestFunctionsTypeInference(t *testing.T) {
	functions := []string{
		`foo([a, b]) = y if { split(a, b, y) }`,
		`bar(x) = y if { count(x, y) }`,
		`baz([x, y]) = z if { sprintf("%s%s", [x, y], z) }`,
		`qux({"bar": x, "foo": y}) = {a: b} if { upper(y, a); json.unmarshal(x, b) }`,
		`corge(x) = y if { qux({"bar": x, "foo": x}, a); baz([a["{5: true}"], "BUZ"], y) }`,
	}
	body := strings.Join(functions, "\n")
	base := "package base\n" + body

	popts := ParserOptions{AllFutureKeywords: true}

	c := NewCompiler()
	if c.Compile(map[string]*Module{"base": MustParseModuleWithOpts(base, popts)}); c.Failed() {
		t.Fatalf("Failed to compile base module: %v", c.Errors)
	}

	tests := []struct {
		body    string
		wantErr bool
	}{
		{
			`fn(_) = y if { data.base.foo(["hello", 5], y) }`,
			true,
		},
		{
			`fn(_) = y if { data.base.foo(["hello", "ll"], y) }`,
			false,
		},
		{
			`fn(_) = y if { data.base.baz(["hello", "ll"], y) }`,
			false,
		},
		{
			`fn(_) = y if { data.base.baz([5, ["foo", "bar", true]], y) }`,
			false,
		},
		{
			`fn(_) = y if { data.base.baz(["hello", {"a": "b", "c": 3}], y) }`,
			false,
		},
		{
			`fn(_) = y if { data.base.corge("this is not json", y) }`,
			false,
		},
		{
			`fn(x) = y if { data.non_existent(x, a); y = a[0] }`,
			true,
		},
		{
			`fn(x) = y if { y = [x] }`,
			false,
		},
		{
			`f(x) = y if { [x] = y }`,
			false,
		},
		{
			`fn(x) = y if { y = {"k": x} }`,
			false,
		},
		{
			`f(x) = y if { {"k": x} = y }`,
			false,
		},
		{
			`p if { [data.base.foo] }`,
			true,
		},
		{
			`p if { x = data.base.foo }`,
			true,
		},
		{
			`p if { data.base.foo(data.base.bar) }`,
			true,
		},
	}

	for n, test := range tests {
		t.Run(fmt.Sprintf("Test Case %d", n), func(t *testing.T) {
			mod := MustParseModuleWithOpts("package test\n"+test.body, popts)
			c := NewCompiler()
			c.Compile(map[string]*Module{"base": MustParseModuleWithOpts(base, popts), "mod": mod})
			if test.wantErr && !c.Failed() {
				t.Error("Expected error but got success")
			} else if !test.wantErr && c.Failed() {
				t.Errorf("Expected success but got error: %v", c.Errors)
			}
		})
	}
}

func TestFunctionTypeInferenceUnappliedWithObjectVarKey(t *testing.T) {

	// Run type inference on a function that constructs an object with a key
	// from args in the head.
	module := MustParseModule(`
		package test
		import rego.v1

		f(x) := y if { y = {x: 1} }
	`)

	elems := []util.T{
		module.Rules[0],
	}

	env, err := newTypeChecker().CheckTypes(newTypeChecker().Env(BuiltinMap), elems, nil)

	if len(err) > 0 {
		t.Fatal(err)
	}

	// Check inferred type for reference to function.
	tpe := env.Get(MustParseRef("data.test.f"))
	exp := types.NewFunction([]types.Type{types.A}, types.NewObject(nil, types.NewDynamicProperty(types.A, types.N)))

	if types.Compare(tpe, exp) != 0 {
		t.Fatalf("Expected %v but got %v", exp, tpe)
	}
}

func TestCheckValidErrors(t *testing.T) {

	module := MustParseModule(`
		package test
		import rego.v1

		p if {
			concat("", 1)  # type error
		}

		q if {
			r(1)
		}

		r(x) = x`)

	module2 := MustParseModule(`
		package test
		import rego.v1

		b if {
			a(1)		# call erroneous function
		}

		a(x) if {
			max("foo")  # max requires an array
		}

		m if {
			1 / "foo"	# type error
		}

		n if {
			m			# call erroneous rule
		}`)

	module3 := MustParseModule(`
		package test
		import rego.v1

		x := {"a" : 1}

		y if {
			z
		}

		z if {
			x[1] == 1	# undefined reference error
		}`)

	tests := map[string]struct {
		module *Module
		numErr int
		query  []string
	}{
		"single_type_error":         {module: module, numErr: 1, query: []string{`data.test.p`}},
		"multiple_type_error":       {module: module2, numErr: 2, query: []string{`data.test.a`, `data.test.m`}},
		"undefined_reference_error": {module: module3, numErr: 1, query: []string{`data.test.z`}},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := NewCompiler()
			c.Compile(map[string]*Module{"test": tc.module})

			if !c.Failed() {
				t.Error("Expected error but got success")
			}

			if len(c.Errors) != tc.numErr {
				t.Fatalf("Expected %v error(s) but got: %v", tc.numErr, c.Errors)
			}

			// check type of the rule/function that contains an error
			for _, q := range tc.query {
				tpe := c.TypeEnv.Get(MustParseRef(q))

				if types.Compare(tpe, types.NewAny()) != 0 {
					t.Fatalf("Expected Any type but got %v", tpe)
				}
			}
		})
	}
}

func TestCheckRefErrIndexOutOfBounds(t *testing.T) {
	tests := []struct {
		note   string
		data   types.Type
		query  string
		ref    string
		pos    int
		index  int
		length int
	}{
		{
			note:   "array var",
			query:  `arr = [1, 2, 3]; arr[3]`,
			ref:    `arr[3]`,
			pos:    1,
			index:  3,
			length: 3,
		},
		{
			note:   "negative index",
			query:  `arr = [1, 2, 3]; arr[-1]`,
			ref:    `arr[-1]`,
			pos:    1,
			index:  -1,
			length: 3,
		},
		{
			note:   "recursive array type",
			data:   types.NewRecursive("#/$defs/pair", types.NewArray([]types.Type{types.S, types.S}, nil)),
			query:  `data.pair[2]`,
			ref:    `data.pair[2]`,
			pos:    2,
			index:  2,
			length: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			env := newTestEnv(nil, BuiltinMap)
			if tc.data != nil {
				env.tree.Put(MustParseRef("data.pair"), tc.data)
			}

			_, errs := newTypeChecker().CheckBody(env, MustParseBody(tc.query))
			if len(errs) != 1 {
				t.Fatalf("Expected exactly one error but got: %v", errs)
			}

			details, ok := errs[0].Details.(*RefErrIndexOutOfBoundsDetail)
			if !ok {
				t.Fatalf("Expected index out of bounds error but got: %v", errs)
			}

			if !details.Ref.Equal(MustParseRef(tc.ref)) || details.Pos != tc.pos || details.Index != tc.index || details.Length != tc.length {
				t.Fatalf("Expected (%v, %v, %v, %v) but got: (%v, %v, %v, %v)", tc.ref, tc.pos, tc.index, tc.length, details.Ref, details.Pos, details.Index, details.Length)
			}
		})
	}

	t.Run("array literal query", func(t *testing.T) {
		_, err := NewCompiler().QueryCompiler().Compile(MustParseBody(`[1][1]`))
		errs, ok := err.(Errors)
		if !ok || len(errs) != 1 {
			t.Fatalf("Expected exactly one error but got: %v", err)
		}

		details, ok := errs[0].Details.(*RefErrIndexOutOfBoundsDetail)
		if !ok {
			t.Fatalf("Expected index out of bounds error but got: %v", errs)
		}

		if !details.Ref.Equal(MustParseRef(`[1][1]`)) || details.Index != 1 || details.Length != 1 {
			t.Fatalf("Expected ([1][1], 1, 1) but got: (%v, %v, %v)", details.Ref, details.Index, details.Length)
		}
	})
}

func TestCheckErrorDetails(t *testing.T) {

	tests := []struct {
		detail   ErrorDetails
		expected []string
	}{
		{
			detail: &RefErrUnsupportedDetail{
				Ref:  MustParseRef("data.foo[x]"),
				Pos:  1,
				Have: types.N,
			},
			expected: []string{
				"data.foo[x]",
				"^^^^^^^^",
				"have: number",
			},
		},
		{
			detail: &RefErrInvalidDetail{
				Ref:  MustParseRef("data.foo[x]"),
				Pos:  2,
				Have: types.N,
				Want: types.S,
			},
			expected: []string{
				"data.foo[x]",
				"         ^",
				"         have (type): number",
				"         want (type): string",
			},
		},
		{
			detail: &RefErrInvalidDetail{
				Ref:  MustParseRef("data.foo[100]"),
				Pos:  2,
				Want: types.S,
				OneOf: []Value{
					String("a"),
					String("b"),
				},
			},
			expected: []string{
				"data.foo[100]",
				"         ^",
				"         have: 100",
				`         want (one of): ["a" "b"]`,
			},
		},
		{
			detail: &RefErrInvalidDetail{
				Ref: MustParseRef("obj.foo"),
				Pos: 1,
			},
			expected: []string{
				"obj.foo",
				"    ^",
				`    have: "foo"`,
				"    want (one of): []",
			},
		},
		{
			detail: &RefErrIndexOutOfBoundsDetail{
				Ref:    MustParseRef("arr[3]"),
				Pos:    1,
				Index:  3,
				Length: 3,
			},
			expected: []string{
				"arr[3]",
				"    ^",
				"    index 3 out of bounds for array of length 3",
			},
		},
		{
			detail: &ArgErrDetail{
				Have: []types.Type{
					types.N,
					types.S,
				},
				Want: types.FuncArgs{
					Args: []types.Type{
						types.S,
						types.S,
					},
				},
			},
			expected: []string{
				"have: (number, string)",
				"want: (string, string)",
			},
		},
	}

	for _, tc := range tests {
		if !slices.Equal(tc.detail.Lines(), tc.expected) {
			t.Errorf("Expected %v for %v but got: %v", tc.expected, tc.detail, tc.detail.Lines())
		}
	}
}

func TestCheckErrorOrdering(t *testing.T) {

	mod := MustParseModule(`
		package test
		import rego.v1

		q = true

		p if { data.test.q = 1 }  # type error: bool = number
		p if { data.test.q = 2 }  # type error: bool = number
	`)

	input := make([]util.T, len(mod.Rules))
	inputReversed := make([]util.T, len(mod.Rules))

	for i := range input {
		input[i] = mod.Rules[i]
		inputReversed[i] = mod.Rules[i]
	}

	inputReversed[1], inputReversed[2] = inputReversed[2], inputReversed[1]

	_, errs1 := newTypeChecker().CheckTypes(nil, input, nil)
	_, errs2 := newTypeChecker().CheckTypes(nil, inputReversed, nil)

	if errs1.Error() != errs2.Error() {
		t.Fatalf("Expected error slices to be equal. errs1:\n\n%v\n\nerrs2:\n\n%v\n\n", errs1, errs2)
	}
}

func TestRewrittenVarsInErrors(t *testing.T) {

	_, errs := newTypeChecker().WithVarRewriter(rewriteVarsInRef(map[Var]Var{
		"__local0__": "foo",
		"__local1__": "bar",
	})).CheckBody(nil, MustParseBody(`__local0__ = [[1]]; __local1__ = "bar"; __local0__[0][__local1__]`))

	if len(errs) != 1 {
		t.Fatal("expected exactly one error but got:", len(errs))
	}

	detail, ok := errs[0].Details.(*RefErrInvalidDetail)
	if !ok {
		t.Fatal("expected invalid ref detail but got:", errs[0].Details)
	}

	if !detail.Ref.Equal(MustParseRef("foo[0][bar]")) {
		t.Fatal("expected ref to be foo[0][bar] but got:", detail.Ref)
	}

}

func newTestEnv(rs []string, builtinMap map[string]*Builtin) *TypeEnv {
	module := MustParseModule(`
		package test
	`)

	// We preallocate enough for at least the base rules.
	// Else cases will cause reallocs, but that's okay.
	elems := make([]util.T, 0, len(rs))

	for i := range rs {
		rule := MustParseRule(rs[i])
		rule.Module = module
		elems = append(elems, rule)
		for next := rule.Else; next != nil; next = next.Else {
			next.Module = module
			elems = append(elems, next)
		}
	}

	env, err := newTypeChecker().CheckTypes(newTypeChecker().Env(builtinMap), elems, nil)
	if len(err) > 0 {
		panic(err)
	}

	return env
}

const inputSchema = `{
	"$schema": "http://json-schema.org/draft-07/schema",
	"$id": "http://example.com/example.json",
	"type": "object",
	"title": "The root schema",
	"description": "The root schema comprises the entire JSON document.",
	"default": {},
	"examples": [
		{
			"user": "alice",
			"operation": "write"
		}
	],
	"required": [
		"user",
		"operation"
	],
	"properties": {
		"user": {
			"$id": "#/properties/user",
			"type": "string",
			"title": "The user schema",
			"description": "An explanation about the purpose of this instance.",
			"default": "",
			"examples": [
				"alice"
			]
		},
		"operation": {
			"$id": "#/properties/operation",
			"type": "string",
			"title": "The operation schema",
			"description": "An explanation about the purpose of this instance.",
			"default": "",
			"examples": [
				"write"
			]
		}
	},
	"additionalProperties": true
}`

const inputSchema2 = `{
    "$schema": "http://json-schema.org/draft-07/schema",
    "$id": "http://example.com/example.json",
    "type": "object",
    "title": "The root schema",
    "description": "The root schema comprises the entire JSON document.",
    "default": {},
    "examples": [
        {
            "operation": "read"
        }
    ],
    "required": [
        "operation"
    ],
    "properties": {
        "operation": {
            "$id": "#/properties/operation",
            "type": "string",
            "title": "The operation schema",
            "description": "An explanation about the purpose of this instance.",
            "default": "",
            "examples": [
                "read"
            ]
        }
    },
    "additionalProperties": true
}`

const dataSchema = `{
    "$schema": "http://json-schema.org/draft-07/schema",
    "$id": "http://example.com/example.json",
    "type": "object",
    "title": "The root schema",
    "description": "The root schema comprises the entire JSON document.",
    "default": {},
    "examples": [
        {
            "alice": [
                "read",
                "write"
            ],
            "bob": [
                "read"
            ]
        }
    ],
    "required": [
        "alice",
        "bob"
    ],
    "properties": {
        "alice": {
            "$id": "#/properties/alice",
            "type": "array",
            "title": "The alice schema",
            "description": "An explanation about the purpose of this instance.",
            "default": [],
            "examples": [
                [
                    "read",
                    "write"
                ]
            ],
            "additionalItems": false,
            "items": {
                "$id": "#/properties/alice/items",
                "type": "string",
                "title": "The items schema",
                "description": "An explanation about the purpose of this instance.",
                "default": "",
                "examples": [
                    [
                        "read",
                        "write"
                    ]
                ]
            }
        },
        "bob": {
            "$id": "#/properties/bob",
            "type": "array",
            "title": "The bob schema",
            "description": "An explanation about the purpose of this instance.",
            "default": [],
            "examples": [
                [
                    "read"
                ]
            ],
            "additionalItems": false,
            "items": {
                "$id": "#/properties/bob/items",
                "type": "string",
                "title": "The items schema",
                "description": "An explanation about the purpose of this instance.",
                "default": "",
                "examples": [
                    [
                        "read"
                    ]
                ]
            }
        }
    },
    "additionalProperties": true
}`

func TestCheckAnnotationRules(t *testing.T) {

	ischema := util.MustUnmarshalJSON([]byte(inputSchema))
	ischema2 := util.MustUnmarshalJSON([]byte(inputSchema2))
	dschema := util.MustUnmarshalJSON([]byte(dataSchema))
	numberSchema := util.MustUnmarshalJSON([]byte(`{"type": "number"}`))
	stringSchema := util.MustUnmarshalJSON([]byte(`{"type": "string"}`))

	module1 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
}`

	module2 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input: schema["whocan-input-schema"]
#   - data.acl: schema["acl-schema"]
whocan[user] {
		access = acl[user]
		access[_] == input.operation
}`

	module3 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input: schema["whocan-input-schema"]
#   - data.acl: schema["acl-schema"]
allow {
	access = data.acl[input.user]
	access[_] == input.operation
}`

	module4 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema.missing
whocan[user] {
		access = acl[user]
		access[_] == input.operation
}`

	module8 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
#   - input.apple.orange: schema["input"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.banana
}`

	module9 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
#   - input.apple.orange: schema["input"]
#   - input.apple.orange.banana: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.orange.banana
}`

	module10 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input.apple.orange: schema["input"]
#   - input.apple.orange.banana: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.orange.banana.fruit
}`

	module11 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input.apple.orange: schema["input"]
#   - input.apple.orange: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.orange.bob
		input.apple.orange.user
}`

	module12 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input: schema["acl-schema"]
allow {
		access = data.acl[input.user]
}`

	module13 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input.apple["orange"]: schema["input"]
allow {
		access = data.acl[input.user]
		input.apple.orange.fruit
}`

	module14 := `
package policy

import data.acl
import input

# METADATA
# scope: rule
# schemas:
#   - input.request.object: schema["acl-schema"]
deny[msg] {
	input.request.kind.kind == "Pod"
	image := input.request.object.spec.typo.containers[_].image
	not startswith(image, "hooli.com/")
}`

	module15 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   -  data.acl: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.orange.banana
}`

	module16 := `
package policy

import data.acl
import input

# METADATA
# scope: rule
# schemas:
#   - data.acl: schema["acl-schema"]
deny[msg] {
	input.request.kind.kinds == "Pod"
	image := input.request.object.spec.containers[_].image
	not startswith(image, "hooli.com/")
	data.blah
}`

	module17 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["acl-schema"]
allow {
		input.alice
}

deny[msg] {
	input.foo
}`

	module18 := `
package policy

import data.acl
import input

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - input.apple.banana: schema["input"]
deny[msg] {
	input.apple.banana
}

deny1[msg] {
	input.apple.banana.foo
}`

	module19 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - data.acl: schema["acl-schema"]
#   - data.acl.foo: schema["input"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		input.apple.orange.banana
		data.acl.foo.blah
}`

	module20 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		data.acl.foo
}`

	module21 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
}

# METADATA for whocan rule
# scope: rule
# schemas:
#   - input: schema["whocan-input-schema"]
#   - data.acl: schema["acl-schema"]
whocan[user] {
		access = acl[user]
		access[_] == input.operation
}`

	module22 := `
package policy

import data.acl
import input

default allow = false

# METADATA
# scope: rule
# schemas:
#   - input: schema["input"]
#   - data.acl: schema["acl-schema"]
allow {
		access = data.acl[input.user]
		access[_] == input.operation
		data.foo
		data.acl.foo
}

# METADATA for whocan rule
# scope: rule
# schemas:
#   - input: schema["whocan-input-schema"]
#   - data.acl: schema["acl-schema"]
whocan[user] {
		access = acl[user]
		access[_] == input.operation.foo

}`

	schemaSet := NewSchemaSet()
	schemaSet.Put(MustParseRef("schema.number"), numberSchema)
	schemaSet.Put(MustParseRef("schema.string"), stringSchema)
	schemaSet.Put(MustParseRef("schema.input"), ischema)
	schemaSet.Put(MustParseRef(`schema["whocan-input-schema"]`), ischema2)
	schemaSet.Put(MustParseRef(`schema["acl-schema"]`), dschema)

	tests := []struct {
		note    string
		modules []string
		err     string
	}{
		{note: "data and input annotations", modules: []string{module1}},
		{note: "correct data override", modules: []string{module2}},
		{note: "incorrect data override", modules: []string{module3}, err: "undefined ref: input.user"},
		{note: "missing schema", modules: []string{module4}, err: "undefined schema: schema.missing"},
		{note: "overriding ref with length greater than one and not existing", modules: []string{module8}, err: "undefined ref: input.apple.banana"},
		{note: "overriding ref with length greater than one and existing prefix", modules: []string{module9}},
		{note: "overriding ref with length greater than one and existing prefix with type error", modules: []string{module10}, err: "undefined ref: input.apple.orange.banana.fruit"},
		{note: "overriding ref with length greater than one and existing ref", modules: []string{module11}, err: "undefined ref: input.apple.orange.user"},
		{note: "overriding ref of size one", modules: []string{module12}, err: "undefined ref: input.user"},
		{note: "overriding annotation written with brackets", modules: []string{module13}, err: "undefined ref: input.apple.orange.fruit"},
		{note: "overriding strict", modules: []string{module14}, err: "undefined ref: input.request.object.spec.typo"},
		{note: "data annotation but no input schema", modules: []string{module15}},
		{note: "data schema annotation does not overly restrict data expression", modules: []string{module16}},
		{note: "correct defer annotation on another rule has no effect base case", modules: []string{module17}},
		{note: "correct defer annotation on another rule has no effect", modules: []string{module18}},
		{note: "overriding ref with data prefix", modules: []string{module19}, err: "data.acl.foo.blah"},
		{note: "data annotation type error", modules: []string{module20}, err: "data.acl.foo"},
		{note: "more than one rule with metadata", modules: []string{module21}},
		{note: "more than one rule with metadata with type error", modules: []string{module22}, err: "undefined ref"},
		{note: "document scope", err: "test1.rego:8: rego_type_error: match error", modules: []string{`package test
# METADATA
# scope: document
# schemas:
# - input.foo: schema.number
p { input.foo = 7 }

p { input.foo = [] }`}},

		{note: "rule scope overrides document scope", modules: []string{`package test

# METADATA
# scope: document
# schemas:
# - input.foo: schema.number
p { input.foo = 7 }

# METADATA
# scope: rule
# schemas:
# - input.foo: schema.string
p { input.foo = "str" }`}},

		{note: "rule scope merges with document scope", err: "test1.rego:15: rego_type_error: match error", modules: []string{`package test

# METADATA
# scope: document
# schemas:
# - input.bar: schema.number
p { input.bar = 7 }

# METADATA
# scope: rule
# schemas:
# - input.foo: schema.string
p {
	input.foo = "str"
	input.bar = "str"
}`}},

		{note: "document scope conflict", err: "test1.rego:9: rego_type_error: document annotation redeclared: test1.rego:3", modules: []string{`package test

# METADATA
# scope: document
# schemas:
# - input.foo: schema.number
p { input.foo = 7 }

# METADATA
# scope: document
# schemas:
# - input.foo: schema.string
p { input.foo = "str" }`}},

		{note: "package scope in other module", modules: []string{`# METADATA
# scope: package
# schemas:
# - input.foo: schema.number
package test`, `package test

p { input.foo = 7 }`}},

		{note: "package scope in other module type conflict", err: "test2.rego:3: rego_type_error: match error", modules: []string{`# METADATA
# scope: package
# schemas:
# - input.foo: schema.string
package test`, `package test

p { input.foo = 7 }`}},

		{note: "package scope conflict", err: "test2.rego:1: rego_type_error: package annotation redeclared: test1.rego:1", modules: []string{`# METADATA
# scope: package
# schemas:
# - input.foo: schema.string
package test`, `# METADATA
# scope: package
# schemas:
# - input.foo: schema.number
package test

p { input.foo = 7 }`}},

		{note: "subpackages scope", err: "test1.rego:7: rego_type_error: match error", modules: []string{`# METADATA
# scope: subpackages
# schemas:
# - input: schema.number
package test

p { input = "str" }`}},

		{note: "document scope overrides subpackages scope", modules: []string{`# METADATA
# scope: subpackages
# schemas:
# - input: schema.number
package test

# METADATA
# scope: document
# schemas:
# - input: schema.string
p { input = "str" }`}},

		{note: "document scope overrides subpackages scope and finds error", err: "test1.rego:11: rego_type_error: match error", modules: []string{`# METADATA
# scope: subpackages
# schemas:
# - input: schema.string
package test

# METADATA
# scope: rule
# schemas:
# - input: schema.number
p { input = "str" }`}},

		{note: "package scope", err: "test1.rego:7: rego_type_error: match error", modules: []string{`# METADATA
# scope: package
# schemas:
# - input: schema.string
package test

p { input = 7 }`}},

		{note: "rule scope overrides package scope", modules: []string{`# METADATA
# scope: package
# schemas:
# - input: schema.string
package test

# METADATA
# scope: rule
# schemas:
# - input: schema.number
p { input = 7 }`}},

		{note: "inline definition", err: "test1.rego:7: rego_type_error: match error", modules: []string{`package test

# METADATA
# scope: rule
# schemas:
# - input: {"type": "string"}
p { input = 7 }`}},
		{note: "document scope is unordered", err: "test1.rego:3: rego_type_error: match error", modules: []string{`package test

p { input = 7 }

# METADATA
# scope: document
# schemas:
# - input: schema.string
p { input = "foo" }`}},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			var modules []*Module
			var elems []util.T

			for i, module := range tc.modules {
				mod, err := ParseModuleWithOpts(fmt.Sprintf("test%d.rego", i+1), module, ParserOptions{
					ProcessAnnotation: true,
					RegoVersion:       RegoV0,
				})
				if err != nil {
					t.Fatal(err)
				}
				modules = append(modules, mod)

				for _, rule := range mod.Rules {
					elems = append(elems, rule)
					for next := rule.Else; next != nil; next = next.Else {
						elems = append(elems, next)
					}
				}
			}

			oldTypeEnv := newTypeChecker().WithSchemaSet(schemaSet).Env(BuiltinMap)
			as, errors := BuildAnnotationSet(modules)
			typeenv, checkErrors := newTypeChecker().WithSchemaSet(schemaSet).CheckTypes(oldTypeEnv, elems, as)
			errors = append(errors, checkErrors...)
			if len(errors) > 0 {
				for _, e := range errors {
					if tc.err == "" || !strings.Contains(e.Error(), tc.err) {
						t.Fatalf("Unexpected check rule error when processing annotations: %v", e)
					}
				}
				return
			} else if tc.err != "" {
				t.Fatalf("Expected error %q but got success", tc.err)
			}

			if oldTypeEnv.tree.children != nil && typeenv.next.tree.children != nil && (typeenv.next.tree.children.Len() != oldTypeEnv.tree.children.Len()) {
				t.Fatal("Unexpected type env")
			}

		})
	}
}

func TestCheckAnnotationSchemaPaths(t *testing.T) {
	const clientSchema = `{"type": "object", "properties": {"name": {"type": "string"}}}`

	tests := []struct {
		note   string
		module string
		other  string
		errs   []string
	}{
		{
			note: "annotated path",
			module: `package p

# METADATA
# schemas:
#   - data.client: ` + clientSchema + `
q if data.client.nme`,
			errs: []string{"policy.rego:6: rego_type_error: undefined ref: data.client.nme"},
		},
		{
			note: "path next to annotated path",
			module: `package p

x := true

# METADATA
# schemas:
#   - data.client: ` + clientSchema + `
q if { x; data.server.nme }`,
		},
		{
			note: "rule next to annotated path",
			module: `package p

x := "a"

# METADATA
# schemas:
#   - data.client: ` + clientSchema + `
q if { y := data.p.x + 1 }`,
			errs: []string{"policy.rego:8: rego_type_error: plus: invalid argument(s)"},
		},
		{
			note: "document containing annotated path",
			module: `package a

# METADATA
# schemas:
#   - data.p.client: ` + clientSchema + `
q if { y := data.p; z := y.x + 1; data.p.client.nme }`,
			other: `package p

x := "a"`,
			errs: []string{
				"policy.rego:6: rego_type_error: plus: invalid argument(s)",
				"policy.rego:6: rego_type_error: undefined ref: data.p.client.nme",
			},
		},
		{
			note: "path into rule",
			module: `package p

r := {"a": 1}

# METADATA
# schemas:
#   - data.p.r.b: {"type": "string"}
q if { y := data.p.r.b + 1; z := data.p.r.a + 1 }`,
			errs: []string{"policy.rego:8: rego_type_error: plus: invalid argument(s)"},
		},
		{
			note: "rule replaced by annotated path",
			module: `package p

r := {"a": 1}

# METADATA
# schemas:
#   - data.p.r: ` + clientSchema + `
q if data.p.r.a`,
			errs: []string{"policy.rego:8: rego_type_error: undefined ref: data.p.r.a"},
		},
		{
			note: "path into earlier annotated path",
			module: `package p

x := true

# METADATA
# schemas:
#   - data.client: ` + clientSchema + `
#   - data.client.name: {"type": "number"}
q if { x; y := data.client.name + 1; data.client.nme }`,
			errs: []string{"policy.rego:9: rego_type_error: undefined ref: data.client.nme"},
		},
		{
			note: "earlier annotated path replaced",
			module: `package p

# METADATA
# schemas:
#   - data.client.id: {"type": "number"}
#   - data.client: ` + clientSchema + `
q if data.client.id`,
			errs: []string{"policy.rego:7: rego_type_error: undefined ref: data.client.id"},
		},
		{
			note: "earlier annotated path replaced by open object",
			module: `package p

x := true

# METADATA
# schemas:
#   - data.client.id: {"type": "number"}
#   - data.client: {"type": "object"}
q if { x; upper(data.client.id) }`,
		},
		{
			note: "path with var",
			module: `package p

x := true

# METADATA
# schemas:
#   - data.foo[y]: ` + clientSchema + `
q if { x; data.foo.a.nme }`,
			errs: []string{"policy.rego:8: rego_type_error: error getting key from value: var requires evaluation"},
		},
		{
			note: "path into input without schema",
			module: `package p

# METADATA
# schemas:
#   - input.params: ` + clientSchema + `
q if { input.params.nme }

# METADATA
# schemas:
#   - input.params: ` + clientSchema + `
r if { some k; input[k]; y := k + 1 }`,
			errs: []string{"policy.rego:6: rego_type_error: undefined ref: input.params.nme"},
		},
		{
			note: "subpackages scope",
			module: `# METADATA
# scope: subpackages
# schemas:
#   - data.client: ` + clientSchema + `
package p

x := "a"

q if { data.client.nme }

r if { y := x + 1 }`,
			errs: []string{
				"policy.rego:9: rego_type_error: undefined ref: data.client.nme",
				"policy.rego:11: rego_type_error: plus: invalid argument(s)",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			module, err := ParseModuleWithOpts("policy.rego", tc.module, ParserOptions{ProcessAnnotation: true})
			if err != nil {
				t.Fatal(err)
			}

			modules := map[string]*Module{"policy.rego": module}
			if tc.other != "" {
				modules["other.rego"] = MustParseModule(tc.other)
			}

			c := NewCompiler().WithUseTypeCheckAnnotations(true)
			c.Compile(modules)

			var errs []string
			for _, err := range c.Errors {
				errs = append(errs, strings.SplitN(err.Error(), "\n", 2)[0])
			}
			if !slices.Equal(errs, tc.errs) {
				t.Fatalf("expected errors:\n\n%s\n\ngot:\n\n%s", strings.Join(tc.errs, "\n"), c.Errors)
			}
		})
	}
}

func TestCheckAnnotationInference(t *testing.T) {

	tests := []struct {
		note    string
		modules map[string]string
		schemas map[string]string
		exp     map[string]types.Type
	}{
		{
			note: "rule scope",
			modules: map[string]string{
				"test.rego": `
package test
import rego.v1

# METADATA
# scope: rule
# schemas:
# - input: schema.foo
p = x if { input = x }

q = p`,
			},
			schemas: map[string]string{
				"schema.foo": `{"type": "number"}`,
			},
			exp: map[string]types.Type{
				"data.test.p": types.N,
				"data.test.q": types.N,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {

			modules := map[string]*Module{}
			for k, v := range tc.modules {
				var err error
				modules[k], err = ParseModuleWithOpts(k, v, ParserOptions{ProcessAnnotation: true})
				if err != nil {
					t.Fatal(err)
				}

				ss := NewSchemaSet()
				for k, v := range tc.schemas {

					ref := MustParseRef(k)
					var schema any
					err = util.Unmarshal([]byte(v), &schema)
					if err != nil {
						t.Fatal(err)
					}

					ss.Put(ref, schema)
				}

				compiler := NewCompiler().
					WithSchemas(ss).
					WithUseTypeCheckAnnotations(true)
				compiler.Compile(modules)
				if compiler.Failed() {
					t.Fatal("unexpected error:", compiler.Errors)
				}

				for k, v := range tc.exp {
					ref := MustParseRef(k)
					result := compiler.TypeEnv.Get(ref)
					if types.Compare(result, v) != 0 {
						t.Errorf("expected %v => %v but got %v", ref, v, result)
					}
				}
			}

		})
	}

}

// TestSchemaCache is a regression test for https://github.com/open-policy-agent/opa/issues/7679
func TestInlinedSchemaAnnotationIgnoredByCache(t *testing.T) {
	policy := `
package test

# METADATA
# schemas:
#   - input.x: {"type": "boolean"}
p if {
	input.x == 42
}

# METADATA
# schemas:
#   - input.x: {"type": "object"}
q if {
	input.x == "foo"
}`

	m, err := ParseModuleWithOpts("policy.rego", policy, ParserOptions{ProcessAnnotation: true})
	if err != nil {
		t.Fatalf("failed to parse module: %v", err)
	}

	ms := map[string]*Module{"policy.rego": m}
	compiler := NewCompiler().WithUseTypeCheckAnnotations(true)
	compiler.Compile(ms)

	if !compiler.Failed() {
		t.Fatal("compiler failures expected, got none")
	}

	expErrs := []string{
		`policy.rego:8: rego_type_error: match error
	left  : boolean
	right : number`,
		`policy.rego:15: rego_type_error: match error
	left  : object[any: any]
	right : string`,
	}

	for _, expErr := range expErrs {
		found := false
		for _, err := range compiler.Errors {
			if strings.Contains(err.Error(), expErr) {
				found = true
				continue
			}
		}
		if !found {
			t.Errorf("expected error:\n\n%s\n\ngot:\n\n%s", expErr, compiler.Errors.Error())
		}
	}
}

func TestRemoteSchema(t *testing.T) {
	schema := `{"type": "boolean"}`

	schemaCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		schemaCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(schema))
	}))
	defer server.Close()

	policy := fmt.Sprintf(`
package test
import rego.v1

# METADATA
# schemas:
# - input: {$ref: "%s"}
p if {
	input == 42
}`, server.URL)

	module, err := ParseModuleWithOpts("policy.rego", policy, ParserOptions{ProcessAnnotation: true})
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]*Module{"policy.rego": module}

	compiler := NewCompiler().
		WithUseTypeCheckAnnotations(true)
	compiler.Compile(modules)

	if !compiler.Failed() {
		t.Fatal("expected error, got none")
	}

	expectedTypeError := "rego_type_error: match error"
	if !strings.Contains(compiler.Errors.Error(), expectedTypeError) {
		t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%s",
			expectedTypeError, compiler.Errors.Error())
	}

	if !schemaCalled {
		t.Fatal("expected schema server to be called, was not")
	}
}

func TestRemoteSchemaHostNotAllowed(t *testing.T) {
	capabilities := CapabilitiesForThisVersion()
	capabilities.AllowNet = []string{}
	schema := `{"type": "boolean"}`

	schemaCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		schemaCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(schema))
	}))
	defer server.Close()

	policy := fmt.Sprintf(`
package test
import rego.v1

# METADATA
# schemas:
# - input: {$ref: "%s"}
p if {
	input == 42
}`, server.URL)

	module, err := ParseModuleWithOpts("policy.rego", policy, ParserOptions{ProcessAnnotation: true})
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]*Module{"policy.rego": module}

	compiler := NewCompiler().
		WithUseTypeCheckAnnotations(true).
		WithCapabilities(capabilities)
	compiler.Compile(modules)

	if !compiler.Failed() {
		t.Fatal("expected error, got none")
	}

	expectedTypeError := "rego_type_error: unable to compile the schema: remote reference loading disabled"
	if !strings.Contains(compiler.Errors.Error(), expectedTypeError) {
		t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%s",
			expectedTypeError, compiler.Errors.Error())
	}

	if schemaCalled {
		t.Fatal("expected schema server to not be called, was")
	}
}

func TestCheckExpectedErrors(t *testing.T) {
	tests := []struct {
		name          string
		policy        string
		expectedError string
	}{
		{
			name: "value with multiple assignments",
			policy: `package p

default f := ""

f := 1
r := f()`,
			expectedError: "rego_type_error: undefined function data.p.f",
		},
		{
			name: "value with one assignments",
			policy: `package p

f := 1
r := f()`,
			expectedError: "rego_type_error: undefined function data.p.f",
		},
		{
			name: "value with no assignments",
			policy: `package p

r := f()`,
			expectedError: "rego_type_error: undefined function f",
		},
		{
			name: "function used as reference",
			policy: `package play

import rego.v1

f(x) := x

allow if {
    some x in f
}`,
			expectedError: "policy.rego:8: rego_type_error: function data.play.f used as reference, not called",
		},
		{
			name: "function used as reference",
			policy: `package play

p if { [data.base.foo] }`,
			expectedError: "policy.rego:3: rego_type_error: function data.base.foo used as reference, not called",
		},
		{
			name: "wrong type used directly",
			policy: `package p

s := sum([1, "foo"])`,
			expectedError: "sum: invalid argument(s)",
		},
		{
			name: "wrong type as reference",
			policy: `package p

a := "foo"
s := sum([1, a])`,
			expectedError: "sum: invalid argument(s)",
		},
		{
			name: "wrong type as reference within rule",
			policy: `package p

allow := s if {
    a := "foo"
    s := sum([1, a])
}`,
			expectedError: "sum: invalid argument(s)",
		},
		{
			name: "compare partial object",
			policy: `package p

obj["a"] := input.a

obj["b"] := input.b

test_obj2 if {
	{"a":"1"} == obj with input as {"a": "1"}
}`,
		},
		// this policy verifies this issue: https://github.com/open-policy-agent/opa/issues/7275
		{
			name: "missing key of empty object literal",
			policy: `package p

p if {
	obj := {}
	obj.bar
}`,
			expectedError: "policy.rego:5: rego_type_error: undefined ref: obj.bar",
		},
		{
			name: "missing key of non-empty object literal",
			policy: `package p

p if {
	obj := {"foo": "bar"}
	obj.bar
}`,
			expectedError: "policy.rego:5: rego_type_error: undefined ref: obj.bar",
		},
		{
			name: "out of range index of empty array literal",
			policy: `package p

p if {
	arr := []
	arr[0]
}`,
			expectedError: "policy.rego:5: rego_type_error: undefined ref: arr[0]",
		},
		{
			name: "member of empty set literal",
			policy: `package p

p if {
	s := set()
	s.foo
}`,
			expectedError: "policy.rego:5: rego_type_error: undefined ref: s.foo",
		},
		{
			name: "member of non-empty set literal",
			policy: `package p

p if {
	s := {"foo"}
	s.foo
}`,
		},
		{
			name: "empty set literal passed to a builtin expecting a set",
			policy: `package p

p if {
	s := set()
	count(s | {1}) == 1
}`,
		},
		{
			name: "iterating an empty object literal",
			policy: `package p

p contains v if {
	some v in {}
}`,
		},
		{
			name: "iterating an empty array literal",
			policy: `package p

p contains v if {
	some v in []
}`,
		},
		{
			name: "iterating an empty set literal",
			policy: `package p

p contains v if {
	some v in set()
}`,
		},
		{
			name: "iterating an empty array bound to a variable",
			policy: `package p

f := out if {
	responses := []
	out := [x | some x in responses; x.required]
}`,
		},
		{
			name: "iterating an empty object bound to a variable",
			policy: `package p

g := out if {
	m := {}
	out := [v | some v in m]
}`,
		},
		{
			name: "iterating an empty array with a bound variable key",
			policy: `package p

p if {
	arr := []
	i := 0
	arr[i]
}`,
		},
		{
			name: "iterating an empty array with a string variable key",
			policy: `package p

p if {
	arr := []
	i := "a"
	arr[i]
}`,
			expectedError: "policy.rego:6: rego_type_error: undefined ref: arr[i]",
		},
		{
			name: "iterating an empty object with a number variable key",
			policy: `package p

p if {
	obj := {}
	i := 1
	obj[i]
}`,
		},
		{
			name: "comparing an element of an empty array to a constant",
			policy: `package p

p if {
	roles := []
	roles[_] == "admin"
}`,
		},
		{
			name: "unifying a constant with an element of an empty array",
			policy: `package p

p if {
	roles := []
	"admin" = roles[_]
}`,
		},
		{
			name: "comparing an element of an empty object to a constant",
			policy: `package p

p if {
	m := {}
	m[_] == "admin"
}`,
		},
		{
			name: "comparing an element of an empty set to a constant",
			policy: `package p

p if {
	s := set()
	s[_] == 1
}`,
		},
		{
			name: "comparing a member of an empty array to a constant",
			policy: `package p

p if {
	roles := []
	some x in roles
	x == "admin"
}`,
		},
		{
			name: "selecting a field of an element of an empty array",
			policy: `package p

p if {
	roles := []
	roles[_].name == "admin"
}`,
		},
		{
			name: "key of object literal with dynamic properties",
			policy: `package p

p if {
	k := "foo"
	obj := {k: 1}
	obj.bar == 1
}`,
		},
		// this policy verifies this issue: https://github.com/open-policy-agent/opa/issues/6751
		{
			name: "compare two partial objects",
			policy: `package p

obj1["a"] := input.a
obj1["b"] := input.b

obj2["x"] := input.x
obj2["y"] := input.y

test if {
	obj1 == obj2
}`,
		},
		// this policy verifies this issue: https://github.com/open-policy-agent/opa/issues/5594
		{
			name: "compare two partial objects 2",
			policy: `package test

obj["a"] := true

obj["b"] := "foo" if {
    input.foo == "bar"
}

test_obj if {
    obj == {
        "a": true
    } with input as {"foo": "baz"}
}`,
		},
		{
			name: "sum with valid number args",
			policy: `package p

a := 1
s := sum([1, a])`,
		},
		{
			name: "sum with untyped var from input",
			policy: `package p

allow := s if {
    s := sum([1, input.a])
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/6260
		{
			name: "object literal with set keys",
			policy: `package bin

a := {1, 2, 3, 4}

b := {3, 4, 5}

c := {4, 5, 6}

d := {
	a: b,
	[1, 2]: c,
}

# this results in a compile error due to type mismatch
output if {
	d == {
		[1, 2]: {4, 5, 6},
		{1, 2, 3, 4}: {3, 4, 5}
	}
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/6736
		{
			name: "check referencing generated map with numeric keys",
			policy: `package p

import rego.v1

nums[x] contains x if some x in [1, 2, 3]

bug if {
    nums[x]
    x == 1
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/6736
		{
			name: "check referencing generated map with numeric keys with some...in",
			policy: `package p

import rego.v1

ns := [1, 2, 3]

nums[x] contains ns if some x in ns

bug if {
	some n1 in ns
	some n2 in nums[n1]
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/5234
		{
			name: "undetermined function args should be any",
			policy: `package p

flatten(k, v) = vs if {
  is_array(v)
  vs = {[k, u] | u = v[_]}
} {
  is_string(v)
  vs = {[k, v]}
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/5234
		{
			name: "undetermined function args",
			policy: `package p

f(x) := y if y := { x | true }

p := f(2)`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/5234
		{
			name: "undetermined function args, reversed operands",
			policy: `package p

flatten(k, v) = vs if {
  is_array(v)
  {[k, u] | u = v[_]} = vs
} {
  is_string(v)
  {[k, v]} = vs
}`,
		},
		// this policy verifies the issue: https://github.com/open-policy-agent/opa/issues/3838
		{
			name: "comparing objects with array keys",
			policy: `package testcase

rule1 if {
    object1 == { [0]: "foo" }
}

object1[key] = value if {
    some i
    value := input[i]
    key := [i]
}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			module, err := ParseModuleWithOpts("policy.rego", tc.policy, ParserOptions{ProcessAnnotation: true})
			if err != nil {
				t.Fatal(err)
			}

			capabilities := CapabilitiesForThisVersion()
			compiler := NewCompiler().
				WithUseTypeCheckAnnotations(true).
				WithCapabilities(capabilities)
			pOpts := ParserOptions{AllFutureKeywords: true}

			functions := []string{
				`foo([a, b]) = y if { split(a, b, y) }`,
			}
			body := strings.Join(functions, "\n")
			base := "package base\n" + body
			compiler.Compile(map[string]*Module{"base": MustParseModuleWithOpts(base, pOpts), "policy.rego": module})

			if tc.expectedError == "" {
				if compiler.Failed() {
					t.Fatalf("expected no error, but got %v", compiler.Errors.Error())
				} else {
					return
				}
			}

			if !compiler.Failed() {
				t.Fatal("expected error, got none")
			}

			if !strings.Contains(compiler.Errors.Error(), tc.expectedError) {
				t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%s",
					tc.expectedError, compiler.Errors.Error())
			}
		})
	}
}

// Verify fix for https://github.com/open-policy-agent/opa/issues/8692
func TestCheckObjectCategoryReturnType(t *testing.T) {
	policy := `package p

	r if {
		%s == 1
	}
	`
	builtins := []string{
		"json.filter({}, [])",
		"json.remove({}, [])",
		"object.union({}, {})",
		"object.union_n([{}, {}])",
		"object.remove({}, [])",
		"object.filter({}, [])",
	}

	for _, b := range builtins {
		t.Run(b, func(t *testing.T) {
			module, err := ParseModule("policy.rego", fmt.Sprintf(policy, b))
			if err != nil {
				t.Fatal(err)
			}

			compiler := NewCompiler().WithCapabilities(CapabilitiesForThisVersion())
			compiler.Compile(map[string]*Module{"policy.rego": module})

			if !compiler.Failed() || !strings.Contains(compiler.Errors.Error(), "rego_type_error: match error") {
				t.Fatal("expected type error, got none")
			}
		})
	}
}

func TestCheckWithModifiers(t *testing.T) {
	tests := []struct {
		note    string
		modules []string
		err     string
	}{
		{
			note: "rule depending on replaced package",
			modules: []string{
				`package root.a
				import data.root
				rule_a := x if { x = {"b": root.b} }`,
				`package root.b
				rule_b if { true }`,
				`package root.a
				test_rule_a if { rule_a == {"b": "1"} with data.root.b as "1" }`,
			},
		},
		{
			note: "replaced document referred to directly",
			modules: []string{
				`package p
				b := true
				q if { data.p.b == "foo" with data.p.b as "foo" }`,
			},
		},
		{
			note: "rule depending on replaced document passed to built-in function",
			modules: []string{
				`package p
				b := true
				a := x if { x = data.p.b }
				q if { lower(data.p.a) == "foo" with data.p.b as "foo" }`,
			},
		},
		{
			note: "rule depending transitively on replaced document",
			modules: []string{
				`package p
				b := true
				a := data.p.b
				c := data.p.a
				q if { lower(data.p.c) == "foo" with data.p.b as "foo" }`,
			},
		},
		{
			note: "rule depending on replaced document inside comprehension",
			modules: []string{
				`package p
				b := true
				a := x if { x = data.p.b }
				q if { [y | y := lower(data.p.a)] == ["foo"] with data.p.b as "foo" }`,
			},
		},
		{
			note: "rule depending on replaced function",
			modules: []string{
				`package p
				f(_) := true
				a := f(1)
				q if { lower(data.p.a) == "foo" with data.p.f as "foo" }`,
			},
		},
		{
			note: "key of a replaced empty default object",
			modules: []string{
				`package p
				default allowed := {}
				a contains x if { some x in allowed.k }
				test_a if { count(a) == 1 with data.p.allowed as {"k": [1]} }`,
			},
		},
		{
			note: "key of a replaced empty default array",
			modules: []string{
				`package p
				default allowed := []
				a := allowed[0]
				test_a if { a == 1 with data.p.allowed as [1] }`,
			},
		},
		{
			note: "key of a replaced empty default set",
			modules: []string{
				`package p
				default s := set()
				a := s[1]
				test_a if { a == 1 with data.p.s as {1} }`,
			},
		},
		{
			note: "key of a replaced rule with an empty default and another definition",
			modules: []string{
				`package p
				default allowed := {}
				allowed := {"z": 1} if { input.x }
				a := allowed.k
				test_a if { a == 1 with data.p.allowed as {"k": 1} }`,
			},
		},
		{
			note: "key of a nested empty collection in a replaced default",
			modules: []string{
				`package p
				default cfg := {"a": {}, "b": [[]], "c": {"d": set()}}
				r := [cfg.a.x, cfg.b[0][0], cfg.c.d[1]]
				test_r if { r == [1, 2, 3] with data.p.cfg as {"a": {"x": 1}, "b": [[2]], "c": {"d": {3}}} }`,
			},
		},
		{
			note: "empty default replaced through an import alias",
			modules: []string{
				`package p
				import data.p as pp
				default allowed := {}
				a := allowed.k
				test_a if { a == 1 with pp.allowed as {"k": 1} }`,
			},
		},
		{
			note: "empty default replaced from another package",
			modules: []string{
				`package p
				default allowed := {}
				a := allowed.k`,
				`package q
				test_a if { data.p.a == 1 with data.p.allowed as {"k": 1} }`,
			},
		},
		{
			note: "empty default replaced by its package",
			modules: []string{
				`package p
				default allowed := {}
				a := allowed.k`,
				`package q
				test_a if { data.p.a == 1 with data.p as {"allowed": {"k": 1}} }`,
			},
		},
		{
			note: "key of an unreplaced empty default next to a replaced one",
			modules: []string{
				`package p
				default replaced := {}
				default other := {}
				a := replaced.k
				b := other.k
				test_a if { a == 1 with data.p.replaced as {"k": 1} }`,
			},
			err: "rego_type_error: undefined ref: data.p.other.k",
		},
		{
			note: "key of an empty default object that is never replaced",
			modules: []string{
				`package p
				default allowed := {}
				a contains x if { some x in allowed.k }`,
			},
			err: "rego_type_error: undefined ref: data.p.allowed.k[__local",
		},
		{
			note: "function replacement arity is still checked",
			modules: []string{
				`package p
				f(_) := true
				mock(_, _) := "foo"
				q if { f(1) with data.p.f as mock }`,
			},
			err: "rego_type_error: data.p.f: arity mismatch",
		},
		{
			note: "variable assigned the replacement value",
			modules: []string{
				`package p
				b := true
				q if { x := data.p.b with data.p.b as "foo"; lower(x) == "foo" }`,
			},
		},
		{
			note: "variable assigned neither the replaced nor the replacement type",
			modules: []string{
				`package p
				b := true
				q if { x := data.p.b with data.p.b as 1; lower(x) == "foo" }`,
			},
			err: "rego_type_error: lower: invalid argument(s)",
		},
		{
			note: "rule not depending on replaced document is still checked",
			modules: []string{
				`package p
				b := true
				a := x if { x = data.p.b }
				other := 1
				q if { lower(data.p.a) == "foo" with data.p.other as "foo" }`,
			},
			err: "rego_type_error: lower: invalid argument(s)",
		},
		{
			note: "expression unrelated to replaced document is still checked",
			modules: []string{
				`package p
				b := true
				q if { x := "foo"; sum([1, x]) == 1 with data.p.b as "foo" }`,
			},
			err: "rego_type_error: sum: invalid argument(s)",
		},
		{
			note: "array element replaced compared with array",
			modules: []string{
				`package p
				p if { input.users == ["bob", "carol"] with input.users[0] as "bob" }`,
			},
		},
		{
			note: "array element replaced passed to built-in function",
			modules: []string{
				`package p
				p if { count(input.users) == 2 with input.users[0] as "x" }`,
			},
		},
		{
			note: "nested field of array element replaced",
			modules: []string{
				`package p
				p if { input.users == [{"name": "bob"}] with input.users[0].name as "bob" }`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			modules := map[string]*Module{}
			for i, module := range tc.modules {
				name := fmt.Sprintf("mod%d.rego", i)
				modules[name] = MustParseModule(module)
			}

			c := NewCompiler()
			c.Compile(modules)

			if tc.err == "" {
				if c.Failed() {
					t.Fatalf("expected no error, got %v", c.Errors)
				}
				return
			}

			if !c.Failed() {
				t.Fatal("expected error, got none")
			}
			if !strings.Contains(c.Errors.Error(), tc.err) {
				t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%s", tc.err, c.Errors.Error())
			}
		})
	}
}

func TestCheckWithTargetsAgainstSchemas(t *testing.T) {
	tests := []struct {
		note   string
		module string
		deps   []string // other modules, compiled with module
		err    string
		row    int
	}{
		{
			note: "undefined input target",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}

test_r if {
	r with input.foo as {}
}`,
			err: "rego_type_error: undefined ref: input.foo",
			row: 9,
		},
		{
			note: "undefined nested input target",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object, properties: {a: {type: string}}, additionalProperties: false}}}
package p

r if input.params.a == "x"

test_r if {
	r with input.params.b as "x"
}`,
			err: "rego_type_error: undefined ref: input.params.b",
			row: 9,
		},
		{
			note: "defined input target",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}

test_r if {
	r with input.params as {}
}`,
		},
		{
			note: "target below an open object",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params.x == 1

test_r if {
	r with input.params.x as 1
}`,
		},
		{
			note: "whole input replaced",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}

test_r if {
	r with input as {"foo": 1}
}`,
		},
		{
			note: "schema overridden for the rule",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}

# METADATA
# schemas:
#   - input: {type: object}
test_r if {
	r with input.foo as {}
}`,
		},
		{
			note: "no schema",
			module: `package p

r if input.params == {}

test_r if {
	r with input.foo as {}
}`,
		},
		{
			note: "undefined data target",
			module: `# METADATA
# schemas:
#   - data.cfg: {type: object, properties: {a: {type: string}}, additionalProperties: false}
package p

r if data.cfg.a == "x"

test_r if {
	r with data.cfg.b as "x"
}`,
			err: "rego_type_error: undefined ref: data.cfg.b",
			row: 9,
		},
		{
			note: "built-in function target",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if time.now_ns() > 0

test_r if {
	r with time.now_ns as 1
}`,
		},
		{
			note: "function rule target",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

f(x) := x

r if f(input.params) == {}

test_r if {
	r with data.p.f as {}
}`,
		},
		{
			note: "target defined for the called rule",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {positions: {type: array}}, additionalProperties: false}
package caller

import data.helper

hits contains h if {
	some pos in input.positions
	h := helper.at with input.position as pos
}`,
			deps: []string{`package helper

# METADATA
# schemas:
#   - input: {type: object, properties: {position: {type: number}}, additionalProperties: false}
at := input.position + 1`},
		},
		{
			note: "target defined for the called rule, expression split by the compiler",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {positions: {type: array}}, additionalProperties: false}
package caller

import data.helper

any_near if {
	count(helper.near) > 0 with input.position as 1
}`,
			deps: []string{`package helper

# METADATA
# schemas:
#   - input: {type: object, properties: {position: {type: number}}, additionalProperties: false}
near contains input.position + 1`},
		},
		{
			note: "undefined target, tests in another package",
			module: `package p_test

test_r if {
	data.p.r with input.foo as {}
}`,
			deps: []string{`# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}`},
			err: "rego_type_error: undefined ref: input.foo",
			row: 4,
		},
		{
			note: "undefined target, expression split by the compiler",
			module: `package p_test

test_s if {
	count(data.p.s) > 0 with input.foo as {}
}`,
			deps: []string{`# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

s contains 1 if input.params == {}`},
			err: "rego_type_error: undefined ref: input.foo",
			row: 4,
		},
		{
			note: "undefined target in a comprehension",
			module: `package p_test

test_r if {
	[x | x := data.p.r with input.foo as {}]
}`,
			deps: []string{`# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if input.params == {}`},
			err: "rego_type_error: undefined ref: input.foo",
			row: 4,
		},
		{
			note: "target defined for a transitive dependency",
			module: `package p_test

test_allow if {
	data.p.allow with input.user as "admin"
}`,
			deps: []string{`package p

allow if data.lib.admin`, `# METADATA
# schemas:
#   - input: {type: object, properties: {user: {type: string}}, additionalProperties: false}
package lib

admin if input.user == "admin"`},
		},
		{
			note: "undefined target for a transitive dependency",
			module: `package p_test

test_allow if {
	data.p.allow with input.usr as "admin"
}`,
			deps: []string{`package p

allow if data.lib.admin`, `# METADATA
# schemas:
#   - input: {type: object, properties: {user: {type: string}}, additionalProperties: false}
package lib

admin if input.user == "admin"`},
			err: "rego_type_error: undefined ref: input.usr",
			row: 4,
		},
		{
			note: "target read by a dependency without a schema",
			module: `package p_test

test_r if {
	data.p.r with input.name as "x"
}`,
			deps: []string{`# METADATA
# schemas:
#   - input: {type: object, properties: {params: {type: object}}}
package p

r if data.util.name == "x"`, `package util

name := input.name`},
		},
		{
			note: "target read by a function that replaces another",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {user: {type: string}}, additionalProperties: false}
package p_test

import data.mocks
import data.p

test_allow if {
	p.allow with http.send as mocks.send with input.fixture as {"ok": true}
}`,
			deps: []string{`package mocks

send(_) := {"body": input.fixture}`, `package p

allow if http.send({"method": "get", "url": "https://example.com"}).body.ok`},
		},
		{
			note: "undefined target with a function that replaces another",
			module: `# METADATA
# schemas:
#   - input: {type: object, properties: {user: {type: string}}, additionalProperties: false}
package p_test

import data.mocks
import data.p

test_allow if {
	p.allow with http.send as mocks.send with input.fixtur as {"ok": true}
}`,
			deps: []string{`package mocks

send(_) := {"body": input.fixture}`, `package p

allow if http.send({"method": "get", "url": "https://example.com"}).body.ok`},
			err: "rego_type_error: undefined ref: input.fixtur",
			row: 10,
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			sources := map[string]string{"policy.rego": tc.module}
			for i, dep := range tc.deps {
				sources[fmt.Sprintf("dep%d.rego", i)] = dep
			}

			modules := make(map[string]*Module, len(sources))
			for name, source := range sources {
				module, err := ParseModuleWithOpts(name, source, ParserOptions{ProcessAnnotation: true})
				if err != nil {
					t.Fatal(err)
				}
				modules[name] = module
			}

			c := NewCompiler().WithUseTypeCheckAnnotations(true)
			c.Compile(modules)

			if tc.err == "" {
				if c.Failed() {
					t.Fatalf("expected no error, got %v", c.Errors)
				}
				return
			}

			if !c.Failed() {
				t.Fatal("expected error, got none")
			}
			if len(c.Errors) != 1 {
				t.Fatalf("expected one error, got %v", c.Errors)
			}
			if !strings.Contains(c.Errors.Error(), tc.err) {
				t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%s", tc.err, c.Errors.Error())
			}
			if loc := c.Errors[0].Location; loc.File != "policy.rego" || loc.Row != tc.row {
				t.Fatalf("expected error on row %d of policy.rego, got %v", tc.row, loc)
			}
		})
	}
}

func TestCheckFunctionBodiesAgainstArgumentTypes(t *testing.T) {
	const fooSchema = `{
		"type": "object",
		"properties": {
			"foo": {"type": "object", "properties": {"bar": {"type": "string"}}},
			"items": {"type": "array", "items": {"type": "object", "properties": {"bar": {"type": "string"}}}},
			"s": {"type": "string"},
			"u": {"anyOf": [{"type": "string"}, {"type": "object", "properties": {"bar": {"type": "string"}}}]}
		}
	}`

	callF := "mod0.rego:2: rego_type_error: data.p.f: invalid argument(s)"
	undefinedBaz := "\tmod0.rego:4: rego_type_error: undefined ref: foo.baz"

	tests := []struct {
		note    string
		modules []string
		schema  string
		errs    []string
	}{
		{
			note: "argument with schema type",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "argument with schema type from annotation",
			modules: []string{`package p

# METADATA
# schemas:
#   - input.foo: {"type": "object", "properties": {"bar": {"type": "string"}}}
c if f(input.foo)

f(foo) if foo.baz`},
			errs: []string{
				"mod0.rego:6: rego_type_error: data.p.f: invalid argument(s)",
				"\tmod0.rego:8: rego_type_error: undefined ref: foo.baz",
			},
		},
		{
			note: "argument with schema type assigned to variable",
			modules: []string{`package p
				c if { x := input.foo; f(x) }

				f(foo) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "argument without schema type",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if foo.baz`},
		},
		{
			note: "object literal argument",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if foo.baz`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "rule value argument",
			modules: []string{`package p
				x := {"bar": "x"}
				c if f(x)
				f(foo) if foo.baz`},
			errs: []string{
				"mod0.rego:3: rego_type_error: data.p.f: invalid argument(s)",
				undefinedBaz,
			},
		},
		{
			note: "scalar argument",
			modules: []string{`package p
				c if f("x")

				f(foo) if foo.baz`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "union argument",
			modules: []string{`package p
				c if f(input.u)

				f(foo) if foo.bar`},
			schema: fooSchema,
		},
		{
			note: "union argument without field",
			modules: []string{`package p
				c if f(input.u)

				f(foo) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "nullable argument",
			modules: []string{`package p
				c if { some x in [null, {"bar": "x"}]; f(x) }

				f(foo) if foo.bar`},
		},
		{
			note: "nullable argument without field",
			modules: []string{`package p
				c if { some x in [null, {"bar": "x"}]; f(x) }

				f(foo) if foo.baz`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "argument with result captured",
			modules: []string{`package p
				c := f(input.foo)

				f(foo) := foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "argument destructured by function head",
			modules: []string{`package p
				c if f({"x": input.foo})

				f({"x": foo}) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "argument not matched by function head",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if foo.baz
				f([foo]) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "argument passed on to another function",
			modules: []string{`package p
				c if g(input.foo)

				f(foo) if foo.baz

				g(x) if f(x)`},
			schema: fooSchema,
			errs: []string{
				"mod0.rego:2: rego_type_error: data.p.g: invalid argument(s)",
				"\tmod0.rego:6: rego_type_error: data.p.f: invalid argument(s)",
				"\t" + undefinedBaz,
			},
		},
		{
			note: "function in another module",
			modules: []string{
				`package p
				import data.lib
				c if lib.f(input.foo)`,
				`package lib

				f(foo) if foo.baz`,
			},
			schema: fooSchema,
			errs: []string{
				"mod0.rego:3: rego_type_error: data.lib.f: invalid argument(s)",
				"\tmod1.rego:3: rego_type_error: undefined ref: foo.baz",
			},
		},
		{
			note: "call in comprehension",
			modules: []string{`package p
				c := [x | some x in input.items; f(x)]

				f(foo) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "negated call",
			modules: []string{`package p
				c if not f(input.foo)

				f(foo) if foo.baz`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "negated ref to missing field",
			modules: []string{`package p
				c := f({"bar": "x"})
				d := f(null)

				f(foo) := foo.baz
				f(foo) := "none" if not foo.baz`},
		},
		{
			note: "negated comparison that can't succeed",
			modules: []string{`package p
				c if f({"bar": 1})

				f(foo) if not foo.bar == "x"`},
		},
		{
			note: "negated block with missing field",
			modules: []string{`package p
				import future.keywords.not
				c if f({"bar": "x"})

				f(foo) if { not { foo.baz }; not { foo.bar; foo.qux } }`},
		},
		{
			note: "negated ref to missing field beside failing expression",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if { not foo.qux; foo.baz }`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "negated call with missing field",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if not g(foo.baz)
				g(x) if x`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "negated call with missing field in not block",
			modules: []string{`package p
				import future.keywords.not
				c if f({"bar": "x"})

				f(foo) if not g(foo.baz)
				g(x) if x`},
		},
		{
			note: "negated call that can't succeed",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if not g(foo)
				g(foo) if foo.baz`},
			errs: []string{
				callF,
				"\tmod0.rego:4: rego_type_error: data.p.g: invalid argument(s)",
				"\t\tmod0.rego:5: rego_type_error: undefined ref: foo.baz",
			},
		},
		{
			note: "calls passing the same type",
			modules: []string{`package p
				c if f(input.foo)
				d if f(input.foo)
				f(foo) if foo.baz`},
			schema: fooSchema,
			errs: []string{
				callF,
				undefinedBaz,
				"mod0.rego:3: rego_type_error: data.p.f: invalid argument(s)",
				undefinedBaz,
			},
		},
		{
			note: "every definition fails",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if foo.baz
				f(foo) if foo.qux`},
			schema: fooSchema,
			errs: []string{
				callF,
				undefinedBaz,
				"\tmod0.rego:5: rego_type_error: undefined ref: foo.qux",
			},
		},
		{
			note: "else fails",
			modules: []string{`package p
				c := f(input.foo)

				f(foo) := foo.baz if { true } else := foo.qux`},
			schema: fooSchema,
			errs: []string{
				callF,
				undefinedBaz,
				"\tmod0.rego:4: rego_type_error: undefined ref: foo.qux",
			},
		},
		{
			note: "another definition succeeds",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if foo.baz
				f(foo) if foo.bar`},
			schema: fooSchema,
		},
		{
			note: "else succeeds",
			modules: []string{`package p
				c := f(input.foo)

				f(foo) := foo.baz if { true } else := foo.bar`},
			schema: fooSchema,
		},
		{
			note: "default definition",
			modules: []string{`package p
				c := f(input.foo)

				default f(_) := ""
				f(foo) := foo.baz`},
			schema: fooSchema,
		},
		{
			note: "definitions checking type",
			modules: []string{`package p
				c if f(input.s)
				d if f(input.foo)
				e if f(input.u)

				f(x) if { is_string(x); x == "a" }
				f(x) if { is_object(x); x.bar == "a" }`},
			schema: fooSchema,
		},
		{
			note: "definition checking type fails",
			modules: []string{`package p
				c if f(input.s)

				f(x) if { is_string(x); x.baz }
				f(x) if { is_object(x); x.baz }`},
			schema: fooSchema,
			errs: []string{
				callF,
				"\tmod0.rego:4: rego_type_error: undefined ref: x.baz",
			},
		},
		{
			note: "type check rejecting argument",
			modules: []string{`package p
				c if f(input.s)
				d if not f(input.s)

				f(x) if { is_object(x); x.bar == "a" }`},
			schema: fooSchema,
		},
		{
			note: "type check passed by argument",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if { is_object(foo); foo.baz }`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "negated type check rejecting argument",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if { not is_object(foo); foo.baz }`},
			schema: fooSchema,
		},
		{
			note: "type check rejecting argument field",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if { is_object(foo.bar); foo.bar.baz }`},
			schema: fooSchema,
		},
		{
			note: "type_name rejecting argument",
			modules: []string{`package p
				c if f(input.s)

				f(x) if { type_name(x) == "object"; x.bar == "a" }
				f(x) if { "object" == type_name(x); x.bar == "a" }
				f(x) if { type_name(x) != "string"; x.bar == "a" }
				f(x) if { not type_name(x) == "string"; x.bar == "a" }
				f(x) if { t := type_name(x); t == "object"; x.bar == "a" }`},
			schema: fooSchema,
		},
		{
			note: "type_name passed by argument",
			modules: []string{`package p
				c if f(input.foo)

				f(foo) if { type_name(foo) == "object"; foo.baz }`},
			schema: fooSchema,
			errs:   []string{callF, undefinedBaz},
		},
		{
			note: "null comparison rejecting argument",
			modules: []string{`package p
				c if not f(null)

				f(x) if { x != null; x.bar == "a" }
				f(x) if { null != x; x.bar == "a" }`},
		},
		{
			note: "null comparison passed by argument",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if { foo != null; foo.baz }`},
			errs: []string{callF, undefinedBaz},
		},
		{
			note: "argument unused by function",
			modules: []string{`package p
				c if f(input.foo)

				f(_) if input.foo.bar`},
			schema: fooSchema,
		},
		{
			note: "function with errors",
			modules: []string{`package p
				c if f({"bar": "x"})

				f(foo) if { foo.baz; 1 == "x" }`},
			errs: []string{"mod0.rego:4: rego_type_error: match error"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.note, func(t *testing.T) {
			modules := map[string]*Module{}
			for i, module := range tc.modules {
				name := fmt.Sprintf("mod%d.rego", i)
				mod, err := ParseModuleWithOpts(name, module, ParserOptions{ProcessAnnotation: true})
				if err != nil {
					t.Fatal(err)
				}
				modules[name] = mod
			}

			c := NewCompiler().WithUseTypeCheckAnnotations(true)
			if tc.schema != "" {
				ss := NewSchemaSet()
				ss.Put(SchemaRootRef, util.MustUnmarshalJSON([]byte(tc.schema)))
				c = c.WithSchemas(ss)
			}
			c.Compile(modules)

			var errs []string
			var add func(Errors, string)
			add = func(es Errors, indent string) {
				for _, err := range es {
					errs = append(errs, indent+strings.SplitN(err.Error(), "\n", 2)[0])
					if d, ok := err.Details.(*callErrDetail); ok {
						add(d.Errors, indent+"\t")
					}
				}
			}
			add(c.Errors, "")
			if !slices.Equal(errs, tc.errs) {
				t.Fatalf("expected errors:\n\n%s\n\ngot:\n\n%s", strings.Join(tc.errs, "\n"), c.Errors)
			}
		})
	}
}

func TestCheckFunctionBodiesAgainstArgumentTypesMessage(t *testing.T) {
	_, err := CompileModules(map[string]string{"p.rego": `package p
c if g({"bar": "x"})
f(foo) if foo.baz
g(x) if f(x)`})

	exp := `1 error occurred: p.rego:2: rego_type_error: data.p.g: invalid argument(s)
	p.rego:4: data.p.f: invalid argument(s)
		p.rego:3: undefined ref: foo.baz
			foo.baz
			    ^
			    have: "baz"
			    want (one of): ["bar"]`
	if err == nil || err.Error() != exp {
		t.Fatalf("expected error:\n\n%s\n\ngot:\n\n%v", exp, err)
	}
}

func TestTypeCheckerEnvResolvesBuiltins(t *testing.T) {
	env := newTypeChecker().Env(BuiltinMap)
	for _, bi := range BuiltinMap {
		if tpe := env.GetByRef(bi.Ref()); tpe == nil || types.Compare(tpe, bi.Decl) != 0 {
			t.Errorf("builtin %v: got %v, want %v", bi.Name, tpe, bi.Decl)
		}
	}
}

func TestCheckRefHeadsNestingOtherRefHeadsTerminates(t *testing.T) {
	t.Parallel()

	_, err := CompileModules(map[string]string{
		"b.rego": `package b
r["a"].f contains 1
r[input.k].f := json.patch({}, [])`,
		"p.rego": `package p
r[k] := data.b.r if some k in ["a", "b"]
r[k].f.g := data.b.r if some k, _ in {"a": 1, "b": 2}`,
		"q.rego": `package q
r[k] := data.p.r[k].f`,
	})
	if err != nil {
		t.Fatal(err)
	}
}
