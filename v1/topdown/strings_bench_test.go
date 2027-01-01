package topdown

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/open-policy-agent/opa/v1/topdown/cache"
	"github.com/open-policy-agent/opa/v1/util"
)

func BenchmarkBulkStartsWithNaive(b *testing.B) {
	data := generateBulkStartsWithInput()
	ctx := b.Context()
	store := inmem.NewFromObject(data)

	compiler := ast.MustCompileModules(map[string]string{
		"test.rego": `
package test

result if {
  startswith(data.strings[_], data.prefixes[_])
}
`,
	})

	query, err := compiler.QueryCompiler().Compile(ast.MustParseBody("data.test.result"))
	if err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		err := storage.Txn(ctx, store, storage.TransactionParams{}, func(txn storage.Transaction) error {
			_, err := NewQuery(query).
				WithCompiler(compiler).
				WithStore(store).
				WithTransaction(txn).
				Run(ctx)

			return err
		})

		if err != nil {
			b.Fatal(err)
		}
	}
}

// 149365 ns/op	  277926 B/op	    4505 allocs/op  // Before, with a patricia trie
// 92848 ns/op	   85821 B/op	    1191 allocs/op  // After, with sort and binary search
func BenchmarkBulkStartsWithOptimized(b *testing.B) {
	data := generateBulkStartsWithInput()
	ctx := b.Context()
	store := inmem.NewFromObject(data)

	compiler := ast.MustCompileModules(map[string]string{
		"test.rego": `
package test

result if {
  strings.any_prefix_match(data.strings, data.prefixes)
}
`,
	})

	query, err := compiler.QueryCompiler().Compile(ast.MustParseBody("data.test.result"))
	if err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		err := storage.Txn(ctx, store, storage.TransactionParams{}, func(txn storage.Transaction) error {
			_, err := NewQuery(query).
				WithCompiler(compiler).
				WithStore(store).
				WithTransaction(txn).
				Run(ctx)

			return err
		})

		if err != nil {
			b.Fatal(err)
		}
	}
}

func generateBulkStartsWithInput() map[string]any {
	strs := make([]string, 0, 1000)
	for i := range 1000 {
		strs = append(strs, fmt.Sprintf("aabbccddeeffgghhiijjkkllmmnnoopp_%d", i))
	}
	prefixes := make([]string, 0, 100)
	for i := range 100 {
		prefixes = append(prefixes, fmt.Sprintf("aabbccddeeffgghhiijjkkllmmnnoorr_%d", i))
	}
	return map[string]any{
		"strings":  strs,
		"prefixes": prefixes,
	}
}

// 276.4 ns/op	     464 B/op	      15 allocs/op  // Before SplitMap
// 255.1 ns/op	     384 B/op	      14 allocs/op  // After SplitMap
func BenchmarkSplit(b *testing.B) {
	bctx := BuiltinContext{}
	operands := []*ast.Term{ast.StringTerm("a.b.c.d.e"), ast.StringTerm(".")}
	exp := eqIter(ast.ArrayTerm(util.SplitMap("a.b.c.d.e", ".", ast.InternedTerm)...))

	for b.Loop() {
		if err := builtinSplit(bctx, operands, exp); err != nil {
			b.Fatal(err)
		}
	}
}

// Now down to 2 allocations per iteration for ASCII strings, more for non-ASCII as that requires
// string/rune conversion. 2 allocations unavoidable - 1 for the new Term and 1 for its Value.
func BenchmarkSubstring(b *testing.B) {
	operands := []*ast.Term{
		// insert any non-asci character to see the difference of that optimization
		ast.StringTerm("The quick brown fox jumps over the lazy dog"),
		ast.InternedTerm(6),
		ast.InternedTerm(10),
	}

	iter := eqIter(ast.StringTerm("ick brown "))

	for b.Loop() {
		if err := builtinSubstring(BuiltinContext{}, operands, iter); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSubstringNoChange/length_6-16         98954520        12.06 ns/op       0 B/op       0 allocs/op
// BenchmarkSubstringNoChange/length_10-16        92523877        12.93 ns/op       0 B/op       0 allocs/op
// BenchmarkSubstringNoChange/length_-1-16        100000000       10.27 ns/op       0 B/op       0 allocs/op
func BenchmarkSubstringNoChange(b *testing.B) {
	base := ast.InternedTerm("foobar")
	iter := eqIter(base)

	operands := []*ast.Term{base, ast.InternedTerm(0), ast.NullTerm()}

	for _, length := range []int{6, 10, -1} {
		b.Run(fmt.Sprintf("length %d", length), func(b *testing.B) {
			operands[2] = ast.InternedTerm(length)
			for b.Loop() {
				if err := builtinSubstring(BuiltinContext{}, operands, iter); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Unicode
// BenchmarkIndexOf-10    	10498884	       114.0 ns/op	     176 B/op	       1 allocs/op
//
// ASCII
// BenchmarkIndexOf-10    	36625468	        31.57 ns/op	       0 B/op	       0 allocs/op
func BenchmarkIndexOf(b *testing.B) {
	operands := []*ast.Term{
		ast.StringTerm("The quick brown fox jumps over the lazy dog"),
		ast.StringTerm("dog"),
	}

	for b.Loop() {
		if err := builtinIndexOf(BuiltinContext{}, operands, eqIter(ast.InternedTerm(40))); err != nil {
			b.Fatal(err)
		}
	}
}

func eqIter(a *ast.Term) func(*ast.Term) error {
	return func(b *ast.Term) error {
		if !a.Equal(b) {
			return fmt.Errorf("expected %v equal to %v", a, b)
		}
		return nil
	}
}

// 0 allocs for numbers between 0 and 100 and base 10, 3 allocs for anything else.
func BenchmarkFormatInt(b *testing.B) {
	operands := []*ast.Term{
		ast.InternedTerm(99),
		ast.InternedTerm(10),
	}
	bctx := BuiltinContext{}
	want := eqIter(ast.StringTerm("99"))

	for b.Loop() {
		if err := builtinFormatInt(bctx, operands, want); err != nil {
			b.Fatal(err)
		}
	}
}

// 0 allocs for numbers between 0 and 100, 3 allocs for anything else.
func BenchmarkSprintfSingleInteger(b *testing.B) {
	operands := []*ast.Term{
		ast.StringTerm("%d"),
		ast.ArrayTerm(
			ast.InternedTerm(99),
		),
	}
	bctx := BuiltinContext{}
	want := eqIter(ast.StringTerm("99"))

	for b.Loop() {
		if err := builtinSprintf(bctx, operands, want); err != nil {
			b.Fatal(err)
		}
	}
}

// This benchmark is not so much about trimming space, but the optimization of returning
// the operand as provided for string operations that don't change the string provided as
// input, like when trimming space around a string that doesn't have any, or replacing a
// substring that doesn't exist. Since string operations are often called in batch, this
// win can be significant.
//
// BenchmarkTrimSpace/trimmable-10        14425539        85.10 ns/op      64 B/op       2 allocs/op
// BenchmarkTrimSpace/not_trimmable-10    87051141        14.47 ns/op       0 B/op       0 allocs/op
func BenchmarkTrimSpace(b *testing.B) {
	bctx := BuiltinContext{}

	cases := []struct {
		input    string
		operands []*ast.Term
	}{
		{
			input:    "trimmable",
			operands: []*ast.Term{ast.StringTerm("  The quick brown fox jumps over the lazy dog  ")},
		},
		{
			input:    "not trimmable",
			operands: []*ast.Term{ast.StringTerm("The quick brown fox jumps over the lazy dog")},
		},
	}

	iter := eqIter(ast.StringTerm("The quick brown fox jumps over the lazy dog"))

	for _, c := range cases {
		b.Run(c.input, func(b *testing.B) {
			b.ResetTimer()
			for b.Loop() {
				if err := builtinTrimSpace(bctx, c.operands, iter); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Benchmark to demonstrate the performance difference when calling lower with a string
// that is already lowercase vs. one that is not. In the former case, the provided operand
// is returned as-is, while in the latter case a new string is allocated and returned.
// While this tests the 'lower' builtin, the same optimization applies to 'upper'.
//
// BenchmarkLower/not_lowercase-10         	 5960936	       198.6 ns/op	      88 B/op	       3 allocs/op
// BenchmarkLower/lowercase-10             	20954871	        57.36 ns/op	       0 B/op	       0 allocs/op
func BenchmarkLower(b *testing.B) {
	lower := ast.StringTerm("the quick brown fox jumps over the lazy dog")
	cases := []struct {
		name     string
		operands []*ast.Term
	}{
		{
			name:     "not lowercase",
			operands: []*ast.Term{ast.StringTerm("The Quick Brown Fox Jumps Over The Lazy Dog")},
		},
		{
			name:     "lowercase",
			operands: []*ast.Term{lower},
		},
	}

	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			bctx := BuiltinContext{}
			for b.Loop() {
				if err := builtinLower(bctx, c.operands, eqIter(lower)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkConcat/100_elements_','_sep-16                  2084217       574 ns/op	     744 B/op	       3 allocs/op
// BenchmarkConcat/100_elements_','_sep,_with_cancel-16     1909150       630 ns/op	     744 B/op	       3 allocs/op
func BenchmarkConcat(b *testing.B) {
	tests := []struct {
		name     string
		operands []*ast.Term
		expected *ast.Term
		cancel   Cancel
	}{
		{
			name:     "0 elements '.' sep",
			operands: []*ast.Term{ast.InternedTerm("."), ast.InternedEmptyArray},
			expected: ast.InternedEmptyString,
		},
		{
			name:     "1 element '.' sep",
			operands: []*ast.Term{ast.InternedTerm("."), ast.ArrayTerm(ast.InternedTerm("foobar"))},
			expected: ast.InternedTerm("foobar"),
		},
		{
			name:     "2 elements '.' sep",
			operands: []*ast.Term{ast.InternedTerm("."), ast.ArrayTerm(ast.InternedTerm("foo"), ast.InternedTerm("bar"))},
			expected: ast.InternedTerm("foo.bar"),
		},
		{
			name:     "2 elements '.' sep, with cancel",
			operands: []*ast.Term{ast.InternedTerm("."), ast.ArrayTerm(ast.InternedTerm("foo"), ast.InternedTerm("bar"))},
			expected: ast.InternedTerm("foo.bar"),
			cancel:   NewCancel(),
		},
		{
			name:     "100 elements ',' sep",
			operands: []*ast.Term{ast.InternedTerm(","), repeatTerm("foobar", 100)},
			expected: ast.StringTerm(strings.Repeat("foobar,", 99) + "foobar"),
		},
		{
			name:     "100 elements ',' sep, with cancel",
			operands: []*ast.Term{ast.InternedTerm(","), repeatTerm("foobar", 100)},
			expected: ast.StringTerm(strings.Repeat("foobar,", 99) + "foobar"),
			cancel:   NewCancel(),
		},
		{
			name:     "100 elements ', ' sep",
			operands: []*ast.Term{ast.InternedTerm(", "), repeatTerm("foobar", 100)},
			expected: ast.StringTerm(strings.Repeat("foobar, ", 99) + "foobar"),
		},
		{
			name:     "100 elements blank sep",
			operands: []*ast.Term{ast.InternedEmptyString, repeatTerm("foobar", 100)},
			expected: ast.StringTerm(strings.Repeat("foobar", 100)),
		},
	}

	for _, test := range tests {
		b.Run(test.name, func(b *testing.B) {
			bctx := BuiltinContext{Cancel: test.cancel}

			for b.Loop() {
				if err := builtinConcat(bctx, test.operands, eqIter(test.expected)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkConcatVsSprintfSimple(b *testing.B) {
	bctx := BuiltinContext{}

	foo := ast.InternedTerm("foo")
	bar := ast.InternedTerm("bar")
	expected := ast.InternedTerm("foobar")

	b.Run("concat foobar", func(b *testing.B) {
		operands := []*ast.Term{ast.InternedEmptyString, ast.ArrayTerm(foo, bar)}

		for b.Loop() {
			if err := builtinConcat(bctx, operands, eqIter(expected)); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("sprintf foobar", func(b *testing.B) {
		operands := []*ast.Term{ast.InternedTerm("%s%s"), ast.ArrayTerm(foo, bar)}

		for b.Loop() {
			if err := builtinSprintf(bctx, operands, eqIter(expected)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// 542.1 ns/op	     552 B/op	      20 allocs/op
// 451.5 ns/op	     424 B/op	      15 allocs/op
func BenchmarkLongSprintf(b *testing.B) {
	bctx := BuiltinContext{}

	operands := []*ast.Term{
		ast.StringTerm("%s %f %s %d %s %v %s %v %s"),
		ast.ArrayTerm(
			ast.InternedTerm("word"),
			ast.FloatNumberTerm(3.14159),
			ast.InternedTerm("more"),
			ast.InternedTerm(55),
			ast.ArrayTerm(ast.InternedTerm("foo"), ast.InternedTerm("bar")),
			ast.SetTerm(ast.InternedTerm("baz")),
			ast.ObjectTerm(ast.Item(ast.InternedTerm("k"), ast.InternedTerm("v"))),
			ast.NullTerm(),
			ast.InternedBooleanTrue,
		),
	}

	expected := ast.StringTerm(`word 3.141590 more 55 ["foo", "bar"] {"baz"} {"k": "v"} null true`)

	for b.Loop() {
		if err := builtinSprintf(bctx, operands, eqIter(expected)); err != nil {
			b.Fatal(err)
		}
	}
}

func repeatTerm(s string, n int) *ast.Term {
	return ast.ArrayTerm(slices.Repeat([]*ast.Term{ast.InternedTerm(s)}, n)...)
}

func BenchmarkSplitLenVsStringsCount(b *testing.B) {
	str := "a.b.c.d.e"

	b.Run("split len", func(b *testing.B) {
		for b.Loop() {
			if len(strings.Split(str, ".")) != 5 {
				b.Fatal("expected 5 elements")
			}
		}
	})

	b.Run("strings count", func(b *testing.B) {
		for b.Loop() {
			if strings.Count(str, ".")+1 != 5 {
				b.Fatal("expected 5 elements")
			}
		}
	})
}

// With an inter-query value cache, compared with matching without a trie on
// every call, which is what an evaluation without one still does:
//
//	                             no trie                       cached trie
//	n=1/m=1000/common=0           3382 ns        49 B/op         64 ns        0 B/op
//	n=1/m=100000/common=0       334400 ns        49 B/op         83 ns        1 B/op
//	n=100/m=1000/common=0        25832 ns     18320 B/op       4118 ns     1864 B/op
//	n=10000/m=10/common=0       646000 ns    164147 B/op     263800 ns   163942 B/op
//	n=10000/m=100000/common=0 10257000 ns   1769574 B/op    1797000 ns   191488 B/op
func BenchmarkAnyPrefixMatch(b *testing.B) {
	for _, n := range []int{1, 100, 10000} {
		for _, m := range []int{10, 1000, 100000} {
			for _, common := range []int{0, 32} {
				strs, prefixes := generateAnyStartsWithAnyInput(n, m, common)
				search := stringsArray(strs)
				if n == 1 {
					// One string, the usual shape in a rule body, is passed as it is.
					search = ast.StringTerm(strs[0])
				}
				operands := []*ast.Term{search, stringsArray(prefixes)}
				for _, cached := range []bool{false, true} {
					b.Run(fmt.Sprintf("n=%d/m=%d/common=%d/cached=%v", n, m, common, cached), func(b *testing.B) {
						bctx := BuiltinContext{}
						if cached {
							bctx.InterQueryBuiltinValueCache = cache.NewInterQueryValueCache(b.Context(), &cache.Config{})
						}
						for b.Loop() {
							if err := builtinAnyPrefixMatch(bctx, operands, func(r *ast.Term) error {
								if r.Value.Compare(ast.Boolean(false)) != 0 {
									b.Fatal("expected no match")
								}
								return nil
							}); err != nil {
								b.Fatal(err)
							}
						}
					})
				}
			}
		}
	}
}

func generateAnyStartsWithAnyInput(n, m, common int) ([]string, []string) {
	rng := rand.New(rand.NewPCG(uint64(n), uint64(m)))
	root := strings.Repeat("x", common)
	strs := make([]string, n)
	for i := range strs {
		strs[i] = fmt.Sprintf("%s/%08x/%04x", root, rng.Uint32(), i)
	}
	prefixes := make([]string, m)
	for i := range prefixes {
		// The trailing "z" can't follow a hex digit, so no prefix matches.
		prefixes[i] = fmt.Sprintf("%s/%08x/z", root, rng.Uint32())
	}
	return strs, prefixes
}

// BenchmarkAnyAffixMatchOneString is the shape a rule body has, one value
// checked against a literal list, matching only on the last member.
func BenchmarkAnyAffixMatchOneString(b *testing.B) {
	for _, m := range []int{10, 1000, 10000} {
		affixes := make([]*ast.Term, m)
		for i := range affixes {
			affixes[i] = ast.StringTerm(fmt.Sprintf("/svc/p%d/", i))
		}
		operands := []*ast.Term{ast.StringTerm(fmt.Sprintf("/svc/p%d/", m-1)), ast.ArrayTerm(affixes...)}

		for name, f := range map[string]BuiltinFunc{"prefix": builtinAnyPrefixMatch, "suffix": builtinAnySuffixMatch} {
			b.Run(fmt.Sprintf("%s/m=%d", name, m), func(b *testing.B) {
				for b.Loop() {
					if err := f(BuiltinContext{}, operands, func(t *ast.Term) error {
						if t.Value != ast.Boolean(true) {
							b.Fatal("expected a match")
						}
						return nil
					}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkReplace(b *testing.B) {
	bctx := BuiltinContext{}
	for _, tc := range []struct{ name, s, old, new string }{
		{"match", "registry.example.com/team/app:latest", "/", "_"},
		{"nomatch", "registry.example.com/team/app:latest", "@", "_"},
		{"longer", "registry.example.com/team/app:latest", "example.com", "internal.local"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			operands := []*ast.Term{ast.StringTerm(tc.s), ast.StringTerm(tc.old), ast.StringTerm(tc.new)}
			for b.Loop() {
				if err := builtinReplace(bctx, operands, func(*ast.Term) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReplaceN(b *testing.B) {
	bctx := BuiltinContext{}
	str := ast.StringTerm("registry.example.com/team/app:latest")
	pair := func(k, v string) [2]*ast.Term { return [2]*ast.Term{ast.StringTerm(k), ast.StringTerm(v)} }
	for _, tc := range []struct {
		name  string
		pairs [][2]*ast.Term
	}{
		{"one-match", [][2]*ast.Term{pair("/", "_")}},
		{"one-nomatch", [][2]*ast.Term{pair("@", "_")}},
		{"three-match", [][2]*ast.Term{pair("/", "_"), pair(":", "-"), pair(".", "_")}},
		{"three-nomatch", [][2]*ast.Term{pair("@", "_"), pair("#", "-"), pair("!", "_")}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			operands := []*ast.Term{ast.ObjectTerm(tc.pairs...), str}
			for b.Loop() {
				if err := builtinReplaceN(bctx, operands, func(*ast.Term) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkIndexOfN(b *testing.B) {
	operands := []*ast.Term{
		ast.StringTerm("The quick brown fox jumps over the lazy dog, the end"),
		ast.StringTerm("the"),
	}

	for b.Loop() {
		if err := builtinIndexOfN(BuiltinContext{}, operands, func(*ast.Term) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}
