package ast

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// Cost of recording generated locals for ref type errors, at 100 modules:
// 9452905 ns/op   6487160 B/op   162824 allocs/op // not recorded
// 9944902 ns/op   6751259 B/op   168040 allocs/op // every subject copied
// 9578020 ns/op   6580108 B/op   163241 allocs/op // copied only where a later stage can rewrite it
func BenchmarkCompileModules(b *testing.B) {
	// The choice of module set is somewhat arbitrary. These rules are
	// representative of the ones that exercise the term-rewriting stages:
	// composite ref subjects, dynamic ref operands and comprehensions all get
	// hoisted into generated locals, so per-hoist work in those stages shows up
	// here. BenchmarkRewriteDynamics covers one of them in isolation, but reuses
	// the same bodies across iterations, so they are already rewritten after the
	// first pass.
	sizes := []int{1, 10, 100}

	for _, size := range sizes {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			base := make(map[string]*Module, size)
			for i := range size {
				base[fmt.Sprintf("mod%d.rego", i)] = MustParseModule(fmt.Sprintf(`package bench.p%d

allow if {
	some x
	input.users[x].roles[_] == "admin"
	data.perms[input.tenant][x]
	count([y | y := input.items[_]; y.n > 0]) > 2
	input.a.b.c[input.i].d == data.z.w[input.j]
}

deny contains msg if {
	msg := input.msgs[input.i].text
	[1, 2][input.k]
}
`, i))
			}

			for _, mode := range []struct {
				name  string
				setup func() *Compiler
			}{{"copy", NewCompiler},
				{"in-place", func() *Compiler { return NewCompiler().WithCompileInPlace(true) }}} {
				b.Run(mode.name, func(b *testing.B) {
					for b.Loop() {
						b.StopTimer()
						modules := make(map[string]*Module, len(base))
						for name, module := range base {
							modules[name] = module.Copy()
						}
						b.StartTimer()

						c := mode.setup()
						if c.Compile(modules); c.Failed() {
							b.Fatal(c.Errors)
						}
					}
				})
			}
		})
	}
}

// Cost of naming the enclosing rule in safety errors, at 5000 unsafe rules:
//
//	 99454653 ns/op // before
//	158294986 ns/op // shared lines looked up per reported error
//	100755675 ns/op // shared lines indexed once per module
func BenchmarkCompileUnsafeRules(b *testing.B) {
	// The safety stages keep checking rules after the error limit is reached, so
	// a module in which every rule is unsafe reports (and discards) an error per
	// rule. That is what the per-module index of shared source lines has to stay
	// off the critical path of -- looking lines up per error is quadratic in the
	// number of rules.
	sizes := []int{100, 1000, 5000}

	for _, size := range sizes {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			var sb strings.Builder
			sb.WriteString("package bench\n\n")
			for i := range size {
				// x is never bound, so every rule fails the safety check.
				fmt.Fprintf(&sb, "p%d if {\n\tx == %d\n}\n\n", i, i)
			}
			base := MustParseModule(sb.String())

			for b.Loop() {
				// Compile rewrites modules in place, so every iteration needs
				// its own copy. Copying is not what we're measuring.
				b.StopTimer()
				module := base.Copy()
				b.StartTimer()

				c := NewCompiler()
				if c.Compile(map[string]*Module{"mod.rego": module}); !c.Failed() {
					b.Fatal("expected safety errors")
				}
			}
		})
	}
}

// Cost of the reordered body's output vars, at a 200 expression body:
//
//	620231000 ns/op // recomputed per candidate expression
//	  5798000 ns/op // only when a candidate closes over something
func BenchmarkCompileLongRuleBodies(b *testing.B) {
	// reorderBodyForSafety walks what it has already placed once per candidate,
	// so long bodies cost quadratically even with nothing closing over anything.
	sizes := []int{20, 50, 200}

	for _, size := range sizes {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			var sb strings.Builder
			sb.WriteString("package bench\n\nallow if {\n\tx0 := input.v[0]\n")
			// Already in a safe order, so the reordering is pure overhead.
			for i := 1; i < size; i++ {
				fmt.Fprintf(&sb, "\tx%d := x%d + input.v[%d]\n", i, i-1, i)
			}

			sb.WriteString("}\n")
			base := MustParseModule(sb.String())

			for b.Loop() {
				// Compile rewrites modules in place, so every iteration needs
				// its own copy. Copying is not what we're measuring.
				b.StopTimer()
				module := base.Copy()
				b.StartTimer()

				c := NewCompiler()
				if c.Compile(map[string]*Module{"mod.rego": module}); c.Failed() {
					b.Fatal(c.Errors)
				}
			}
		})
	}
}

// We time only the body safety check, on bodies with closures.
func BenchmarkCheckSafetyRuleBodiesClosures(b *testing.B) {
	tests := []struct {
		note  string
		sizes []int
		mod   func(n int) string
	}{
		{
			// No closure body has locals, so there is nothing to close over.
			note:  "nested",
			sizes: []int{10, 100, 1000},
			mod: func(n int) string {
				return "p := " + strings.Repeat("[1 | ", n) + "true" + strings.Repeat("]", n)
			},
		},
		{
			// Each comprehension closes over the local bound just before it.
			note:  "in-order",
			sizes: []int{20, 50, 200},
			mod: func(n int) string {
				var sb strings.Builder
				sb.WriteString("p if {\n\tx0 := input.v\n")
				for i := 1; i < n; i++ {
					fmt.Fprintf(&sb, "\tx%d := [x%d | true]\n", i, i-1)
				}
				sb.WriteString("}")
				return sb.String()
			},
		},
		{
			// As above, but in reverse, so every pass places a single expression.
			note:  "reversed",
			sizes: []int{20, 50, 100},
			mod: func(n int) string {
				var sb strings.Builder
				sb.WriteString("p if {\n")
				for i := n - 1; i > 0; i-- {
					fmt.Fprintf(&sb, "\tx%d = [x%d | true]\n", i, i-1)
				}
				sb.WriteString("\tx0 = input.v\n}")
				return sb.String()
			},
		},
	}

	for _, tc := range tests {
		for _, n := range tc.sizes {
			b.Run(fmt.Sprintf("%s/%d", tc.note, n), func(b *testing.B) {
				benchCheckSafetyRuleBodies(b, MustParseModule("package bench\n\n"+tc.mod(n)))
			})
		}
	}
}

// BenchmarkCheckSafetyRuleBodiesChains times only the body safety check, on
// long chains where each expression binds a new var from the previous one.
func BenchmarkCheckSafetyRuleBodiesChains(b *testing.B) {
	tests := []struct {
		note string
		expr string // format for expression i, given i-1 and i
	}{
		{note: "eq", expr: "\tx%[2]d = x%[1]d\n"},
		{note: "call", expr: "\tplus(x%[1]d, 1, x%[2]d)\n"},
	}

	for _, tc := range tests {
		for _, n := range []int{500, 1000, 2000} {
			b.Run(fmt.Sprintf("%s/%d", tc.note, n), func(b *testing.B) {
				var sb strings.Builder
				sb.WriteString("package bench\n\np if {\n\tx0 = input.v\n")
				for i := 1; i < n; i++ {
					fmt.Fprintf(&sb, tc.expr, i-1, i)
				}
				sb.WriteString("}")
				benchCheckSafetyRuleBodies(b, MustParseModule(sb.String()))
			})
		}
	}
}

// benchCheckSafetyRuleBodies times only the body safety check on base.
func benchCheckSafetyRuleBodies(b *testing.B, base *Module) {
	b.Helper()
	for b.Loop() {
		// We only time the safety check. The stages before it rewrite the
		// module in place, so every iteration needs its own copy.
		b.StopTimer()
		c := NewCompiler()
		c.Modules = map[string]*Module{"mod.rego": base.Copy()}
		compileStages(c, StageCheckSafetyRuleHeads)
		if c.Failed() {
			b.Fatal(c.Errors)
		}
		b.StartTimer()

		c.checkSafetyRuleBodies()
		if c.Failed() {
			b.Fatal(c.Errors)
		}
	}
}

func BenchmarkRewriteDynamics(b *testing.B) {
	// The choice of query to use is somewhat arbitrary. This query is
	// representative of the ones that result from partial evaluation on IAM
	// data models (e.g., a triple glob match on subject/action/resource.)
	body := MustParseBody(`
		glob.match("a:*", [":"], input.abcdef.x12345);
		glob.match("a:*", [":"], input.abcdef.y12345);
		glob.match("a:*", [":"], input.abcdef.z12345)
	`)
	sizes := []int{1, 10, 100, 1000, 10000, 100000}
	queries := makeQueriesForRewriteDynamicsBenchmark(sizes, body)

	for i := range sizes {
		b.Run(strconv.Itoa(sizes[i]), func(b *testing.B) {
			factory := newEqualityFactory(newLocalVarGenerator("q", nil))
			b.ResetTimer()
			for b.Loop() {
				for _, body := range queries[i] {
					rewriteDynamics(factory, body)
				}
			}
		})
	}
}

// 32.38 ns/op	      31 B/op	       1 allocs/op // String concatenation
// 18.77 ns/op	      23 B/op	       1 allocs/op // []byte appends
func BenchmarkGenerateLocalVar(b *testing.B) {
	g := newLocalVarGenerator("q", nil)

	for b.Loop() {
		g.Generate()
	}
}

func makeQueriesForRewriteDynamicsBenchmark(sizes []int, body Body) [][]Body {
	queries := make([][]Body, len(sizes))

	for i := range queries {
		queries[i] = make([]Body, sizes[i])
		for j := range sizes[i] {
			queries[i][j] = body.Copy()
		}
	}

	return queries
}

// Layered helper rules: the recursion check must not rescan what each rule reaches.
func BenchmarkCompileRuleLayers(b *testing.B) {
	const depth = 10
	for _, width := range []int{50, 200} {
		var sb strings.Builder
		sb.WriteString("package bench\n\n")
		for d := range depth - 1 {
			for w := range width {
				for k := range 3 {
					fmt.Fprintf(&sb, "l%d_%d if l%d_%d\n", d, w, d+1, (w+k)%width)
				}
			}
		}
		for w := range width {
			fmt.Fprintf(&sb, "l%d_%d if input.x == %d\n", depth-1, w, w)
		}
		base := MustParseModule(sb.String())

		b.Run(strconv.Itoa(width*depth), func(b *testing.B) {
			for b.Loop() {
				// Compile rewrites modules in place, so each iteration needs a copy.
				b.StopTimer()
				mod := base.Copy()
				b.StartTimer()

				c := NewCompiler()
				if c.Compile(map[string]*Module{"a.rego": mod}); c.Failed() {
					b.Fatal(c.Errors)
				}
			}
		})
	}
}

// Rules typed with a schema for a path in data, like Regal's LSP rules. At 1000 rules:
//
//	81406003 ns/op // type of data computed for each rule
//	10279679 ns/op // nodes along the path copied instead
func BenchmarkCompileDataSchemaAnnotations(b *testing.B) {
	for _, n := range []int{100, 1000} {
		var sb strings.Builder
		sb.WriteString(`# METADATA
# scope: subpackages
# schemas:
#   - data.config: {"type": "object", "properties": {"enabled": {"type": "boolean"}}}
package bench

`)
		for i := range n {
			fmt.Fprintf(&sb, "r%d if data.config.enabled\n", i)
		}
		base := MustParseModuleWithOpts(sb.String(), ParserOptions{ProcessAnnotation: true})

		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				mod := base.Copy()
				b.StartTimer()

				c := NewCompiler().WithUseTypeCheckAnnotations(true)
				if c.Compile(map[string]*Module{"a.rego": mod}); c.Failed() {
					b.Fatal(c.Errors)
				}
			}
		})
	}
}
