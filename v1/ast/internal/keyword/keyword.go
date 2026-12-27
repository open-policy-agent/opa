// Copyright 2026 The OPA Authors. All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package keyword defines constants and helpers for efficient handling of Rego keywords.
package keyword

import (
	"iter"
	"math/bits"
	"strings"

	"github.com/open-policy-agent/opa/v1/util"
)

type Bits uint32

const (
	Package Bits = 1 << iota
	Import
	As
	Default
	Else
	Not
	Some
	With
	Null
	True
	False
	// V1
	In
	Every
	Contains
	If
	// V2
	And
	Or
)

const (
	RegoBits     = Package | Import | As | Default | Else | Not | Some | With | Null | True | False
	FutureBits   = FutureV0Bits | FutureV1Bits
	FutureV0Bits = In | Every | Contains | If
	FutureV1Bits = Not | And | Or
	FutureV2Bits = 0 // None yet
)

var keywordNames = [...]string{
	"package",
	"import",
	"as",
	"default",
	"else",
	"not",
	"some",
	"with",
	"null",
	"true",
	"false",
	"in",
	"every",
	"contains",
	"if",
	"and",
	"or",
}

// Named converts a string or byte slice to the corresponding [Bits] value.
// Returns 0 if provided value matches no known keyword.
func Named[T ~string | ~[]byte](s T) Bits {
	// Note that this does not allocate in the []byte case
	// as the string coversion is optimized by the Go compiler.
	switch string(s) {
	case "package":
		return Package
	case "import":
		return Import
	case "as":
		return As
	case "default":
		return Default
	case "else":
		return Else
	case "not":
		return Not
	case "some":
		return Some
	case "with":
		return With
	case "null":
		return Null
	case "true":
		return True
	case "false":
		return False
	case "in":
		return In
	case "every":
		return Every
	case "contains":
		return Contains
	case "if":
		return If
	case "and":
		return And
	case "or":
		return Or
	default:
		return 0
	}
}

// Has reports whether the given keyword is set in the [Bits] value.
func (k Bits) Has(keyword Bits) bool {
	return k&keyword != 0
}

func (k Bits) String() string {
	if k == 0 {
		return ""
	}

	// if only one bit is set, return the string literal directly
	if k&(k-1) == 0 {
		idx := bits.TrailingZeros32(uint32(k))
		if idx < len(keywordNames) {
			return keywordNames[idx]
		}
		return ""
	}

	var b strings.Builder
	b.Grow(bits.OnesCount32(uint32(k)) * 7)

	first := true
	for k != 0 {
		if i := bits.TrailingZeros32(uint32(k)); i < len(keywordNames) {
			if !first {
				b.WriteString(", ")
			}
			b.WriteString(keywordNames[i])
			first = false
		}
		k &= k - 1
	}

	return b.String()
}

// Names returns the names of the keywords represented in the [Bits] value.
func (k Bits) Names() []string {
	if k == 0 {
		return nil
	}

	names := make([]string, 0, bits.OnesCount32(uint32(k)))

	for k != 0 {
		// index of lowest set bit
		if idx := bits.TrailingZeros32(uint32(k)); idx < len(keywordNames) {
			names = append(names, keywordNames[idx])
		}
		// clear lowest set
		k &= k - 1
	}

	return util.Sorted(names)
}

// Values returns a sequence of individual [Bits] values set in the [Bits] value.
func (k Bits) Values() iter.Seq[Bits] {
	return func(yield func(Bits) bool) {
		for k != 0 {
			bit := k & -k
			if !yield(bit) {
				return
			}
			k &= k - 1
		}
	}
}
