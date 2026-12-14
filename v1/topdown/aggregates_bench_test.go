package topdown

import (
	"math"
	"slices"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
)

// BenchmarkSumInt/array-16         	37944013	        29.12 ns/op	       0 B/op	       0 allocs/op
// BenchmarkSumInt/set-16           	39113215	        29.92 ns/op	       0 B/op	       0 allocs/op
func BenchmarkSumInt(b *testing.B) {
	rng := slices.Collect(ast.InternedIntRange(1, 7))
	arr := ast.ArrayTerm(rng...)
	set := ast.SetTerm(rng...)
	exp := eqIter(ast.InternedTerm(21))

	b.Run("array", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{arr}, exp))
		}
	})

	b.Run("set", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{set}, exp))
		}
	})
}

// BenchmarkSumFloat/array-16         	  719290	      1673 ns/op	    1824 B/op	      61 allocs/op
// BenchmarkSumFloat/set-16           	  727786	      1779 ns/op	    1824 B/op	      61 allocs/op
func BenchmarkSumFloat(b *testing.B) {
	rng := []*ast.Term{
		ast.FloatNumberTerm(1.1), ast.FloatNumberTerm(2.2), ast.FloatNumberTerm(3.3),
		ast.FloatNumberTerm(4.4), ast.FloatNumberTerm(5.5), ast.FloatNumberTerm(6.6),
	}
	arr := ast.ArrayTerm(rng...)
	set := ast.SetTerm(rng...)
	exp := eqIter(ast.FloatNumberTerm(23.1))

	b.Run("array", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{arr}, exp))
		}
	})

	b.Run("set", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{set}, exp))
		}
	})
}

// BenchmarkSumMixed/array-16         	  719431	      1637 ns/op	    1872 B/op	      64 allocs/op
// BenchmarkSumMixed/set-16           	  738159	      1831 ns/op	    1872 B/op	      64 allocs/op
func BenchmarkSumMixed(b *testing.B) {
	rng := []*ast.Term{
		ast.InternedTerm(1), ast.InternedTerm(2), ast.InternedTerm(3),
		ast.FloatNumberTerm(4.4), ast.FloatNumberTerm(5.5), ast.FloatNumberTerm(6.6),
	}
	arr := ast.ArrayTerm(rng...)
	set := ast.SetTerm(rng...)
	exp := eqIter(ast.FloatNumberTerm(22.5))

	b.Run("array", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{arr}, exp))
		}
	})

	b.Run("set", func(b *testing.B) {
		for b.Loop() {
			checkNoErr(b, builtinSum(BuiltinContext{}, []*ast.Term{set}, exp))
		}
	})
}

// Allocs are for the result which is outside the interned range
// 1157 ns/op	      45 B/op	       3 allocs/op
func BenchmarkSumAllUint8sArray(b *testing.B) {
	arr := ast.ArrayTerm(slices.Collect(ast.InternedIntRange(0, math.MaxUint8+1))...)
	ops := []*ast.Term{arr}

	for b.Loop() {
		checkNoErr(b, builtinSum(BuiltinContext{}, ops, noOpIter))
	}
}

// BenchmarkMember/set-16         	81601833	        14.58 ns/op	       0 B/op	       0 allocs/op
// BenchmarkMember/array-16       	 1245658	        961.1 ns/op	       0 B/op	       0 allocs/op
// BenchmarkMember/object-16      	90483236	        13.14 ns/op	       0 B/op	       0 allocs/op
func BenchmarkMember(b *testing.B) {
	key := ast.InternedTerm(99)
	val := key
	exp := eqIter(ast.InternedTerm(true))

	b.Run("set", func(b *testing.B) {
		set := ast.SetTerm(slices.Collect(ast.InternedIntRange(1, 100))...)
		ops := []*ast.Term{key, set}

		for b.Loop() {
			checkNoErr(b, builtinMember(BuiltinContext{}, ops, exp))
		}
	})

	b.Run("array", func(b *testing.B) {
		arr := ast.ArrayTerm(slices.Collect(ast.InternedIntRange(1, 100))...)
		ops := []*ast.Term{key, arr}

		for b.Loop() {
			checkNoErr(b, builtinMember(BuiltinContext{}, ops, exp))
		}
	})

	b.Run("object", func(b *testing.B) {
		obj := ast.NewObject()
		for i := 1; i <= 100; i++ {
			obj.Insert(ast.InternedTerm(i), ast.InternedTerm(i))
		}
		ops := []*ast.Term{key, val, ast.NewTerm(obj)}

		for b.Loop() {
			checkNoErr(b, builtinMemberWithKey(BuiltinContext{}, ops, exp))
		}
	})
}

// Was
// BenchmarkMemberWithKey/set-16         	error
// BenchmarkMemberWithKey/array-16       	58668218	        20.41 ns/op	       0 B/op	       0 allocs/op
// BenchmarkMemberWithKey/object-16      	61149481	        20.33 ns/op	       0 B/op	       0 allocs/op
//
// Now
// BenchmarkMemberWithKey/set-16         	79370059	        15.04 ns/op	       0 B/op	       0 allocs/op
// BenchmarkMemberWithKey/array-16       	97242430	        12.00 ns/op	       0 B/op	       0 allocs/op
// BenchmarkMemberWithKey/object-16      	96117901	        12.63 ns/op	       0 B/op	       0 allocs/op
func BenchmarkMemberWithKey(b *testing.B) {
	key, val := ast.InternedTerm(99), ast.InternedTerm(99)
	exp := eqIter(ast.InternedBooleanTrue)

	b.Run("set", func(b *testing.B) {
		ops := []*ast.Term{key, key, ast.SetTerm(slices.Collect(ast.InternedIntRange(1, 100))...)}

		for b.Loop() {
			checkNoErr(b, builtinMemberWithKey(BuiltinContext{}, ops, exp))
		}
	})

	b.Run("array", func(b *testing.B) {
		key := ast.InternedTerm(98)
		ops := []*ast.Term{key, val, ast.ArrayTerm(slices.Collect(ast.InternedIntRange(1, 100))...)}

		for b.Loop() {
			checkNoErr(b, builtinMemberWithKey(BuiltinContext{}, ops, exp))
		}
	})

	b.Run("object", func(b *testing.B) {
		obj := ast.NewObject()
		for i := 1; i <= 100; i++ {
			obj.Insert(ast.InternedTerm(i), ast.InternedTerm(i))
		}
		ops := []*ast.Term{key, val, ast.NewTerm(obj)}

		for b.Loop() {
			checkNoErr(b, builtinMemberWithKey(BuiltinContext{}, ops, exp))
		}
	})
}

func checkNoErr(tb testing.TB, err error) {
	if err != nil {
		tb.Fatalf("unexpected error: %v", err)
	}
}
