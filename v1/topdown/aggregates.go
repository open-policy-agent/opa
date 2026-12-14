// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package topdown

import (
	"errors"
	"math/big"
	"slices"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/topdown/builtins"
	"github.com/open-policy-agent/opa/v1/util"
)

func builtinCount(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		return iter(ast.InternedTerm(a.Len()))
	case ast.Object:
		return iter(ast.InternedTerm(a.Len()))
	case ast.Set:
		return iter(ast.InternedTerm(a.Len()))
	case ast.String:
		return iter(ast.InternedTerm(len([]rune(a))))
	}
	return builtins.NewOperandTypeErr(1, operands[0].Value, "array", "object", "set", "string")
}

// termIterable is satisfied by both *ast.Array and ast.Set.
type termIterable interface {
	Iter(func(*ast.Term) error) error
}

// exactIntAccumulate accumulates the numbers in a with op on exact big.Ints, reporting false if
// any element is not an integer, in which case the caller falls back to the float path.
//
// That float path accumulates in a big.Float carrying the default mantissa, so integers needing
// more significant bits are silently rounded.
func exactIntAccumulate[T termIterable](a T, init int64, op func(z, x, y *big.Int) *big.Int) (ast.Number, bool) {
	acc := big.NewInt(init)
	exact := true

	_ = a.Iter(func(x *ast.Term) error {
		if !exact {
			return nil
		}
		n, ok := x.Value.(ast.Numeric)
		if !ok {
			exact = false
			return nil
		}
		i, err := numericToBigInt(n)
		if err != nil {
			exact = false
			return nil
		}
		op(acc, acc, i)
		return nil
	})

	if !exact {
		return "", false
	}
	return builtins.IntToNumber(acc), true
}

func numericToBigInt(n ast.Numeric) (*big.Int, error) {
	// Avoid parsing string if n can be represented as an int64 directly.
	if i64, ok := n.Int64(); ok {
		return big.NewInt(i64), nil
	}
	// Integer literals are parsed exactly. Going through NumberToFloat first would round any
	// value needing more than the big.Float default mantissa, and because the rounded value is
	// itself an integer, the accuracy check below cannot detect that it happened.
	if i, ok := new(big.Int).SetString(n.String(), 10); ok {
		return i, nil
	}
	// Fractional and exponent forms. big.Rat parses both exactly, so a value such as 1e30 stays
	// exact, and a genuinely fractional value is rejected rather than silently truncated.
	r, ok := new(big.Rat).SetString(n.String())
	if !ok || !r.IsInt() {
		return nil, errors.New("illegal value")
	}
	return new(big.Int).Set(r.Num()), nil
}

func numericIntoFloat(dst *big.Float, n ast.Numeric) *big.Float {
	dst = util.Or(dst, util.New)
	if _, ok := dst.SetString(n.String()); !ok {
		panic("illegal value")
	}
	return dst
}

// addInt returns x+y, reporting false if the sum overflows an int64 so the caller
// can fall back to exact big.Int accumulation instead of wrapping silently.
func addInt(x, y int64) (int64, bool) {
	sum := x + y
	return sum, !(((x ^ sum) & (y ^ sum)) < 0) // branchless overflow check
}

func builtinSum(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		// Fast path for arrays of integers
		var is int64
		bail := a.Until(func(x *ast.Term) bool {
			if n, ok := x.Value.(ast.Int64er); ok {
				if i, ok := n.Int64(); ok {
					if s, ok := addInt(is, i); ok {
						is = s
						return false
					}
				}
			}
			return true
		})
		if !bail {
			return iter(ast.InternedTerm(is))
		}

		// A non-integer element, or an integer sum that would overflow the
		// machine int: accumulate on exact big.Ints, falling back to floats for
		// genuinely non-integer input.
		if n, ok := exactIntAccumulate(a, 0, (*big.Int).Add); ok {
			return iter(ast.NewTerm(n))
		}

		sum := new(big.Float)
		tmp := new(big.Float)
		err := a.Iter(func(x *ast.Term) error {
			n, ok := x.Value.(ast.Numeric)
			if !ok {
				return builtins.NewOperandElementErr(1, a, x.Value, "number")
			}
			sum = sum.Add(sum, numericIntoFloat(tmp, n))
			return nil
		})
		if err != nil {
			return err
		}
		return iter(ast.NewTerm(builtins.FloatToNumber(sum)))
	case ast.Set:
		// Fast path for sets of integers
		var is int64
		bail := false
		for _, term := range a.Slice() {
			if n, ok := term.Value.(ast.Int64er); ok {
				if i, ok := n.Int64(); ok {
					if s, ok := addInt(is, i); ok {
						is = s
						continue
					}
				}
			}
			bail = true
			break
		}
		if !bail {
			return iter(ast.InternedTerm(is))
		}

		if n, ok := exactIntAccumulate(a, 0, (*big.Int).Add); ok {
			return iter(ast.NewTerm(n))
		}

		sum := new(big.Float)
		tmp := new(big.Float)

		for _, term := range a.Slice() {
			n, ok := term.Value.(ast.Numeric)
			if !ok {
				return builtins.NewOperandElementErr(1, a, term.Value, "number")
			}
			sum = sum.Add(sum, numericIntoFloat(tmp, n))
		}
		return iter(ast.NewTerm(builtins.FloatToNumber(sum)))
	}
	return builtins.NewOperandTypeErr(1, operands[0].Value, "set", "array")
}

func builtinProduct(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		if n, ok := exactIntAccumulate(a, 1, (*big.Int).Mul); ok {
			return iter(ast.NewTerm(n))
		}

		product := big.NewFloat(1)
		tmp := new(big.Float)
		err := a.Iter(func(x *ast.Term) error {
			n, ok := x.Value.(ast.Numeric)
			if !ok {
				return builtins.NewOperandElementErr(1, a, x.Value, "number")
			}
			product = product.Mul(product, numericIntoFloat(tmp, n))
			return nil
		})
		if err != nil {
			return err
		}
		return iter(ast.NewTerm(builtins.FloatToNumber(product)))
	case ast.Set:
		if n, ok := exactIntAccumulate(a, 1, (*big.Int).Mul); ok {
			return iter(ast.NewTerm(n))
		}

		product := big.NewFloat(1)
		tmp := new(big.Float)
		err := a.Iter(func(x *ast.Term) error {
			n, ok := x.Value.(ast.Numeric)
			if !ok {
				return builtins.NewOperandElementErr(1, a, x.Value, "number")
			}
			product = product.Mul(product, numericIntoFloat(tmp, n))
			return nil
		})
		if err != nil {
			return err
		}
		return iter(ast.NewTerm(builtins.FloatToNumber(product)))
	}
	return builtins.NewOperandTypeErr(1, operands[0].Value, "set", "array")
}

func builtinMax(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		if a.Len() == 0 {
			return nil
		}
		max, maxIndex := a.Elem(0).Value, 0
		for i := 1; i < a.Len(); i++ {
			if val := a.Elem(i).Value; max.Compare(val) <= 0 {
				max, maxIndex = val, i
			}
		}
		return iter(a.Elem(maxIndex))
	case ast.Set:
		if a.Len() == 0 {
			return nil
		}
		return iter(slices.MaxFunc(a.Slice(), ast.TermValueCompare))
	}

	return builtins.NewOperandTypeErr(1, operands[0].Value, "set", "array")
}

func builtinMin(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		if a.Len() == 0 {
			return nil
		}
		min, minIndex := a.Elem(0).Value, 0
		for i := 1; i < a.Len(); i++ {
			if val := a.Elem(i).Value; min.Compare(val) >= 0 {
				min, minIndex = val, i
			}
		}
		return iter(a.Elem(minIndex))
	case ast.Set:
		if a.Len() == 0 {
			return nil
		}
		return iter(slices.MinFunc(a.Slice(), ast.TermValueCompare))
	}

	return builtins.NewOperandTypeErr(1, operands[0].Value, "set", "array")
}

func builtinSort(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch a := operands[0].Value.(type) {
	case *ast.Array:
		return iter(ast.NewTerm(a.Sorted()))
	case ast.Set:
		return iter(ast.NewTerm(a.Sorted()))
	}
	return builtins.NewOperandTypeErr(1, operands[0].Value, "set", "array")
}

func builtinAll(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch val := operands[0].Value.(type) {
	case ast.Set:
		return iter(ast.InternedTerm(util.Every(val.Slice(), ast.InternedBooleanTrue.Equal)))
	case *ast.Array:
		notTrue := func(term *ast.Term) bool { return !ast.InternedBooleanTrue.Equal(term) }
		return iter(ast.InternedTerm(!val.Until(notTrue)))
	default:
		return builtins.NewOperandTypeErr(1, operands[0].Value, "array", "set")
	}
}

func builtinAny(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch val := operands[0].Value.(type) {
	case ast.Set:
		res := val.Len() > 0 && val.Contains(ast.InternedTerm(true))
		return iter(ast.InternedTerm(res))
	case *ast.Array:
		return iter(ast.InternedTerm(val.Until(ast.InternedTerm(true).Equal)))
	default:
		return builtins.NewOperandTypeErr(1, operands[0].Value, "array", "set")
	}
}

func builtinMember(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	switch c := operands[1].Value.(type) {
	case ast.Set:
		return iter(ast.InternedTerm(c.Contains(operands[0])))
	case *ast.Array:
		return iter(ast.InternedTerm(c.Until(operands[0].Equal)))
	case ast.Object:
		ki := ast.BorrowKeysIterator(c)
		defer ast.ReturnKeysIterator(ki)

		for k, more := ki.Next(); more; k, more = ki.Next() {
			if operands[0].Equal(c.Get(k)) {
				return iter(ast.InternedTerm(true))
			}
		}
	}
	return iter(ast.InternedTerm(false))
}

func builtinMemberWithKey(_ BuiltinContext, operands []*ast.Term, iter func(*ast.Term) error) error {
	type getter interface {
		Get(*ast.Term) *ast.Term
	}
	col, key, val := operands[2], operands[0], operands[1]
	switch c := col.Value.(type) {
	case ast.Set:
		return iter(ast.InternedTerm(c.Contains(key) && key.Equal(val)))
	case getter:
		return iter(ast.InternedTerm(val.Equal(c.Get(key))))
	}
	return iter(ast.InternedTerm(false))
}

func init() {
	RegisterBuiltinFunc(ast.Count.Name, builtinCount)
	RegisterBuiltinFunc(ast.Sum.Name, builtinSum)
	RegisterBuiltinFunc(ast.Product.Name, builtinProduct)
	RegisterBuiltinFunc(ast.Max.Name, builtinMax)
	RegisterBuiltinFunc(ast.Min.Name, builtinMin)
	RegisterBuiltinFunc(ast.Sort.Name, builtinSort)
	RegisterBuiltinFunc(ast.Any.Name, builtinAny)
	RegisterBuiltinFunc(ast.All.Name, builtinAll)
	RegisterBuiltinFunc(ast.Member.Name, builtinMember)
	RegisterBuiltinFunc(ast.MemberWithKey.Name, builtinMemberWithKey)
}
