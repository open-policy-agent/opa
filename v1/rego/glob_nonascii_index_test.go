package rego

import "testing"

func TestRegoGlobMatchNonASCIIDelimiterIndexing(t *testing.T) {
	ctx := t.Context()
	module := `
	package policy

	default allow := false

	allow if not deny

	deny if glob.match("user\u00b7*", ["\u00b7"], input.path)
	`

	pq, err := New(Query("data.policy.allow"), Module("policy.rego", module)).PrepareForEval(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		path  string
		allow bool
	}{
		{name: "division sign is not the delimiter", path: "user\u00b7\u00f7x", allow: false},
		{name: "delimiter splits matching segments", path: "user\u00b7abc", allow: false},
		{name: "different prefix is allowed", path: "admin\u00b7abc", allow: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]any{"path": tc.path}
			var got [2]any
			for i, indexing := range []bool{true, false} {
				rs, err := pq.Eval(ctx, EvalInput(input), EvalRuleIndexing(indexing))
				if err != nil {
					t.Fatal(err)
				}
				if len(rs) != 1 {
					t.Fatalf("expected one result, got %v", rs)
				}
				got[i] = rs[0].Expressions[0].Value
			}
			if got[0] != got[1] {
				t.Fatalf("indexed result %v != unindexed result %v", got[0], got[1])
			}
			if got[0] != tc.allow {
				t.Fatalf("expected allow=%v, got %v", tc.allow, got[0])
			}
		})
	}
}
