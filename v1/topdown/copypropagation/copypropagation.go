// Copyright 2018 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package copypropagation

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/util"
)

// CopyPropagator implements a simple copy propagation optimization to remove
// intermediate variables in partial evaluation results.
//
// For example, given the query: input.x > 1 where 'input' is unknown, the
// compiled query would become input.x = a; a > 1 which would remain in the
// partial evaluation result. The CopyPropagator will remove the variable
// assignment so that partial evaluation simply outputs input.x > 1.
//
// In many cases, copy propagation can remove all variables from the result of
// partial evaluation which simplifies evaluation for non-OPA consumers.
//
// In some cases, copy propagation cannot remove all variables. If the output of
// a built-in call is subsequently used as a ref head, the output variable must
// be kept. For example. sort(input, x); x[0] == 1. In this case, copy
// propagation cannot replace x[0] == 1 with sort(input, x)[0] == 1 as this is
// not legal.
type CopyPropagator struct {
	livevars           ast.VarSet // vars that must be preserved in the resulting query
	sorted             []ast.Var  // sorted copy of vars to ensure deterministic result
	ensureNonEmptyBody bool
	compiler           *ast.Compiler
	localvargen        *localVarGenerator
	// placeholders holds vars synthesized to keep a ref alive for its definedness.
	// They appear nowhere else, so their bindings can be emitted as the bare ref.
	placeholders ast.VarSet
	// wildcards counts the wildcards generated, shared with the propagators of not bodies.
	wildcards *int
}

type localVarGenerator struct {
	next int
}

func (l *localVarGenerator) Generate() ast.Var {
	result := ast.Var(fmt.Sprintf("__localcp%d__", l.next))
	l.next++
	return result

}

// wildcard returns a fresh wildcard term.
func (p *CopyPropagator) wildcard() *ast.Term {
	*p.wildcards++
	return ast.VarTerm(ast.WildcardPrefix + "cp" + strconv.Itoa(*p.wildcards))
}

// generatePlaceholder returns a fresh local variable, recorded as a placeholder.
func (p *CopyPropagator) generatePlaceholder() ast.Var {
	v := p.localvargen.Generate()
	p.placeholders.Add(v)
	return v
}

// New returns a new CopyPropagator that optimizes queries while preserving vars
// in the livevars set.
func New(livevars ast.VarSet) *CopyPropagator {
	return &CopyPropagator{livevars: livevars, sorted: util.KeysSorted(livevars), localvargen: &localVarGenerator{}, placeholders: ast.NewVarSet(), wildcards: new(int)}
}

// WithEnsureNonEmptyBody configures p to ensure that results are always non-empty.
func (p *CopyPropagator) WithEnsureNonEmptyBody(yes bool) *CopyPropagator {
	p.ensureNonEmptyBody = yes
	return p
}

// WithCompiler configures the compiler to read from while processing the query. This
// should be the same compiler used to compile the original policy.
func (p *CopyPropagator) WithCompiler(c *ast.Compiler) *CopyPropagator {
	p.compiler = c
	return p
}

// Apply executes the copy propagation optimization and returns a new query.
func (p *CopyPropagator) Apply(query ast.Body) ast.Body {
	uf, ok := makeDisjointSets(p.livevars, query)
	if !ok {
		return query
	}

	// Compute set of vars that appear in the head of refs in the query. If a var
	// is dereferenced, we can plug it with a constant value, but it is not always
	// optimal to do so.
	// TODO: Improve the algorithm for when we should plug constants/calls/etc
	headvars := ast.NewVarSet()
	ast.WalkRefs(query, func(x ast.Ref) bool {
		if v, ok := x[0].Value.(ast.Var); ok {
			if root, ok := uf.Find(v); ok {
				root.constant = nil
				headvars.Add(root.key.(ast.Var))
			} else {
				headvars.Add(v)
			}
		}
		return false
	})

	// Vars used in a negated expression. A call bound to such a var is not plugged
	// anywhere, so that the call is evaluated once and its result reused.
	negvars := ast.NewVarSet()
	for _, expr := range query {
		if expr.IsNegated() {
			ast.WalkVars(expr, func(v ast.Var) bool {
				if root, ok := uf.Find(v); ok {
					if rv, ok := root.Value().(ast.Var); ok {
						v = rv
					}
				}
				negvars.Add(v)
				return false
			})
		}
	}

	result := ast.NewBody()
	removedEqs := ast.NewValueMap()

	for _, expr := range query {
		pctx := &plugContext{
			removedEqs: removedEqs,
			uf:         uf,
			negated:    expr.IsNegated(),
			headvars:   headvars,
			negvars:    negvars,
		}

		expr = p.plugBindings(pctx, expr)

		// Recurse into not-bodies after plugging outer bindings.
		if n, ok := expr.Terms.(*ast.Not); ok {
			innerLive := p.computeNotBodyLivevars(uf, removedEqs, n.Body)
			innerCp := New(innerLive).
				WithEnsureNonEmptyBody(true).
				WithCompiler(p.compiler)
			innerCp.wildcards = p.wildcards
			n.Body = innerCp.Apply(n.Body)
		}

		if p.updateBindings(pctx, expr) {
			result.Append(expr)
		}
	}

	// Run post-processing step on the query to ensure that all live vars are bound
	// in the result. The plugging that happens above substitutes all vars in the
	// same set with the root.
	//
	// This step should run before the next step to prevent unnecessary bindings
	// from being added to the result. For example:
	//
	// - Given the following result: <empty>
	// - Given the following removed equalities: "x = input.x" and "y = input"
	// - Given the following liveset: {x}
	//
	// If this step were to run AFTER the following step, the output would be:
	//
	//	x = input.x; y = input
	//
	// Even though y = input is not required.
	for _, v := range p.sorted {
		if root, ok := uf.Find(v); ok {
			if root.constant != nil {
				result.Append(ast.Equality.Expr(ast.NewTerm(v), root.constant))
			} else if b := removedEqs.Get(root.key); b != nil {
				result.Append(ast.Equality.Expr(ast.NewTerm(v), ast.NewTerm(b)))
			} else if root.key != v {
				result.Append(ast.Equality.Expr(ast.NewTerm(v), ast.NewTerm(root.key)))
			}
		}
	}

	// Run post-processing step on query to ensure that all killed exprs are
	// accounted for. There are several cases we look for:
	//
	// * If an expr is killed but the binding is never used, the query
	//   must still include the expr. For example, given the query 'input.x = a' and
	//   an empty livevar set, the result must include the ref input.x otherwise the
	//   query could be satisfied without input.x being defined.
	//
	// * If an expr is killed that provided safety to vars which are not
	//   otherwise being made safe by the current result.
	//
	// For any of these cases we re-add the removed equality expression
	// to the current result.

	// Invariant: Live vars are bound (above) and reserved vars are implicitly ground.
	safe := ast.NewVarSetOfSize(len(p.livevars) + len(ast.ReservedVars) + 6)
	safe.Update(ast.ReservedVars)
	safe.Update(p.livevars)
	safe.Update(ast.OutputVarsFromBody(p.compiler, result, safe))
	unsafe := result.Vars(ast.SafetyCheckVisitorParamsWithArity(p.compiler.GetArity)).Diff(safe)

	// Calls and longer refs first: a re-added call already requires the refs it
	// contains to be defined, which makes their own bindings redundant.
	sorted := sortbindings(removedEqs)
	slices.SortStableFunc(sorted, func(a, b *binding) int {
		return definednessRank(b.v) - definednessRank(a.v)
	})

	for _, b := range sorted {
		removedEq := ast.Equality.Expr(ast.NewTerm(b.k), ast.NewTerm(b.v))

		providesSafety := false
		outputVars := ast.OutputVarsFromExpr(p.compiler, removedEq, safe)
		if unsafe.DiffCount(outputVars) < len(unsafe) {
			unsafe = unsafe.Diff(outputVars)
			providesSafety = true
		}

		safevarRef := false // don't add something like `_ = input`
		if r, ok := b.v.(ast.Ref); ok {
			if len(r) == 1 {
				if v, ok := r[0].Value.(ast.Var); ok {
					safevarRef = safe.Contains(v)
				}
			}
		}

		// A use under negation does not require the bound value to be defined.
		// If the value is only used that way, removing the binding would make
		// the query succeed where it originally failed, so the definedness is
		// required explicitly.
		positive, negated := usedIn(b.v, result)

		if !providesSafety && !safevarRef && !positive && negated {
			// The bound var has no other use in the result than being negated: only
			// require the value to be defined, without binding a named var.
			result.Append(ast.Equality.Expr(p.wildcard(), ast.NewTerm(b.v)))
			continue
		}

		if providesSafety || (!safevarRef && !positive) {
			// For a placeholder key, emit the bare ref rather than `__localcp0__ =
			// input.project`: both only require the ref to be defined, but the
			// equality leaks the internal var into results (#6378).
			if expr := p.placeholderRef(b); expr != nil {
				result.Append(expr)
			} else {
				result.Append(removedEq)
			}
			safe.Update(outputVars)
		}
	}

	if len(unsafe) > 0 {
		// NOTE(tsandall): This should be impossible but if it does occur, throw
		// away the result rather than generating unsafe output.
		return query
	}

	if p.ensureNonEmptyBody && len(result) == 0 {
		true_ := ast.NewExpr(ast.BooleanTerm(true))
		true_.Generated = true
		result = append(result, true_)
	}

	return result
}

// plugBindings applies the binding list and union-find to x. This process
// removes as many variables as possible.
func (*CopyPropagator) plugBindings(pctx *plugContext, expr *ast.Expr) *ast.Expr {

	xform := bindingPlugTransform{
		pctx: pctx,
	}

	// Deep copy the expression as it may be mutated during the transform and
	// the caller running copy propagation may have references to the
	// expression. Note, the transform does not contain any error paths and
	// should never return a non-expression value for the root so consider
	// errors unreachable.
	x, err := ast.Transform(xform, expr.Copy())

	expr, ok := x.(*ast.Expr)
	if !ok || err != nil {
		panic("unreachable")
	}
	return expr
}

type bindingPlugTransform struct {
	pctx *plugContext
}

func (t bindingPlugTransform) Transform(x any) (any, error) {
	switch x := x.(type) {
	case ast.Var:
		return t.plugBindingsVar(t.pctx, x), nil
	case ast.Ref:
		return t.plugBindingsRef(t.pctx, x), nil
	default:
		return x, nil
	}
}

func (bindingPlugTransform) plugBindingsVar(pctx *plugContext, v ast.Var) ast.Value {
	var result ast.Value = v

	// Apply union-find to remove redundant variables from input.
	root, ok := pctx.uf.Find(result)
	if ok {
		result = root.Value()
	}

	// Apply binding list to substitute remaining vars.
	v, ok = result.(ast.Var)
	if !ok {
		return ast.CopyValue(result)
	}
	b := pctx.removedEqs.Get(result)
	if b == nil {
		return result
	}
	if pctx.negated && !b.IsGround() {
		return result
	}
	if isCall(b) && (pctx.negated || pctx.negvars.Contains(v)) {
		return result
	}

	if ast.NewTerm(b).Vars().Contains(v) {
		return result
	}

	// Copied: Transform goes on to rewrite what this returns in place, and b
	// is shared with the bindings, which can hold terms of the compiled modules.
	return ast.CopyValue(b)
}

func (bindingPlugTransform) plugBindingsRef(pctx *plugContext, v ast.Ref) ast.Ref {

	// Apply union-find to remove redundant variables from input.
	if root, ok := pctx.uf.Find(v[0].Value); ok {
		v[0].Value = root.Value()
	}

	result := v

	// Refs require special handling. If the head of the ref was killed, then
	// the rest of the ref must be concatenated with the new base.
	if b := pctx.removedEqs.Get(v[0].Value); b != nil {
		if !pctx.negated || b.IsGround() {
			var base ast.Ref
			switch x := b.(type) {
			case ast.Ref:
				base = x.Copy()
			default:
				base = ast.Ref{ast.NewTerm(ast.CopyValue(x))}
			}
			result = base.Concat(v[1:])
		}
	}

	return result
}

// updateBindings returns false if the expression can be killed. If the
// expression is killed, the binding list is updated to map a var to value.
func (p *CopyPropagator) updateBindings(pctx *plugContext, expr *ast.Expr) bool {
	switch {
	case pctx.negated || len(expr.With) > 0:
		return true

	case expr.IsEquality():
		a, b := expr.Operand(0), expr.Operand(1)
		if a.Equal(b) {
			if p.livevarRef(a) {
				pctx.removedEqs.Put(p.generatePlaceholder(), a.Value)
			}
			return false
		}
		k, v, keep := p.updateBindingsEq(a, b)
		if !keep {
			if v != nil {
				pctx.removedEqs.Put(k, v)
			}
			return false
		}

	case expr.IsCall():
		terms := expr.Terms.([]*ast.Term)
		if p.compiler.GetArity(expr.Operator()) == len(terms)-2 { // with captured output
			output := terms[len(terms)-1]
			if k, ok := output.Value.(ast.Var); ok && !p.livevars.Contains(k) && !pctx.headvars.Contains(k) {
				pctx.removedEqs.Put(k, ast.CallTerm(terms[:len(terms)-1]...).Value)
				return false
			}
		}
	}
	return !isNoop(expr)
}

func (p *CopyPropagator) livevarRef(a *ast.Term) bool {
	ref, ok := a.Value.(ast.Ref)
	if !ok {
		return false
	}

	for _, v := range p.sorted {
		if v.Equal(ref[0].Value) {
			return true
		}
	}

	return false
}

// placeholderRef returns the ref a placeholder binding maps to, wrapped as a
// bare expression, or nil if b is not a placeholder-to-ref binding.
func (p *CopyPropagator) placeholderRef(b *binding) *ast.Expr {
	k, ok := b.k.(ast.Var)
	if !ok || !p.placeholders.Contains(k) {
		return nil
	}
	if _, ok = b.v.(ast.Ref); !ok {
		return nil
	}
	return ast.NewExpr(ast.NewTerm(b.v))
}

func (p *CopyPropagator) updateBindingsEq(a, b *ast.Term) (ast.Var, ast.Value, bool) {
	k, v, keep := p.updateBindingsEqAsymmetric(a, b)
	if !keep {
		return k, v, keep
	}
	return p.updateBindingsEqAsymmetric(b, a)
}

func (p *CopyPropagator) updateBindingsEqAsymmetric(a, b *ast.Term) (ast.Var, ast.Value, bool) {
	k, ok := a.Value.(ast.Var)
	if !ok || p.livevars.Contains(k) {
		return "", nil, true
	}

	switch b.Value.(type) {
	case ast.Ref, ast.Call:
		return k, b.Value, false
	}

	return "", nil, true
}

// computeNotBodyLivevars returns the set of variables that must be treated as
// live when recursing into a Not body. A variable is live if it appears in the
// Not body and is bound or visible in the outer scope.
func (p *CopyPropagator) computeNotBodyLivevars(uf *unionFind, removedEqs *ast.ValueMap, body ast.Body) ast.VarSet {
	innerLive := ast.NewVarSet()
	// Closures, including nested not bodies, can use vars of the outer scope too,
	// so all vars of the body are considered.
	ast.WalkVars(body, func(v ast.Var) bool {
		if p.livevars.Contains(v) || ufFound(uf, v) || removedEqs.Get(v) != nil {
			innerLive.Add(v)
		}
		return false
	})
	return innerLive
}

func ufFound(uf *unionFind, v ast.Var) bool {
	_, ok := uf.Find(v)
	return ok
}

type plugContext struct {
	removedEqs *ast.ValueMap
	uf         *unionFind
	headvars   ast.VarSet
	negvars    ast.VarSet
	negated    bool
}

type binding struct {
	k, v ast.Value
}

// usedIn reports whether value is used in x outside of negated expressions
// (positive), and whether it is used under negation (negated).
func usedIn(value ast.Value, x any) (positive, negated bool) {
	var negDepth int

	var vis *ast.GenericVisitor
	vis = ast.NewGenericVisitor(func(x any) bool {
		switch x := x.(type) {
		case *ast.Expr:
			if x.IsNegated() {
				// Walk the expression here, as the visitor has no post-visit hook.
				negDepth++
				if terms, ok := x.Terms.([]*ast.Term); ok {
					for _, t := range terms {
						vis.Walk(t)
					}
				} else {
					vis.Walk(x.Terms)
				}
				for _, w := range x.With {
					vis.Walk(w)
				}
				negDepth--
				return true
			}
		case *ast.Every: // skip body
			vis.Walk(x.Key)
			vis.Walk(x.Value)
			vis.Walk(x.Domain)
			return true
		case *ast.ArrayComprehension, *ast.ObjectComprehension, *ast.SetComprehension: // skip
			return true
		case ast.Ref:
			var match bool
			if v, ok := value.(ast.Ref); ok {
				match = x.HasPrefix(v)
			} else {
				match = x.Equal(value)
			}
			if match {
				return record(negDepth, &positive, &negated)
			}
		case ast.Value:
			if x.Compare(value) == 0 {
				return record(negDepth, &positive, &negated)
			}
		}
		return positive
	})
	vis.Walk(x)
	return positive, negated
}

func record(negDepth int, positive, negated *bool) bool {
	if negDepth > 0 {
		*negated = true
		return false
	}
	*positive = true
	return true
}

func sortbindings(bindings *ast.ValueMap) []*binding {
	sorted := make([]*binding, 0, bindings.Len())
	bindings.Iter(func(k ast.Value, v ast.Value) bool {
		sorted = append(sorted, &binding{k, v})
		return false
	})
	return util.SortedFunc(sorted, func(a, b *binding) int {
		return b.k.Compare(a.k)
	})
}

// makeDisjointSets builds the union-find structure for the query. The structure
// is built by processing all of the equality exprs in the query. Sets represent
// vars that must be equal to each other. In addition to vars, each set can have
// at most one constant. If the query contains expressions that cannot be
// satisfied (e.g., because a set has multiple constants) this function returns
// false.
func makeDisjointSets(livevars ast.VarSet, query ast.Body) (*unionFind, bool) {
	uf := newUnionFind(func(r1, r2 *unionFindRoot) (*unionFindRoot, *unionFindRoot) {
		if v, ok := r1.key.(ast.Var); ok && livevars.Contains(v) {
			return r1, r2
		}
		return r2, r1
	})
	for _, expr := range query {
		if expr.IsEquality() && !expr.Negated && len(expr.With) == 0 {
			a, b := expr.Operand(0), expr.Operand(1)
			_, aIsVar := a.Value.(ast.Var)
			_, bIsVar := b.Value.(ast.Var)

			switch {
			case aIsVar && bIsVar:
				if _, ok := uf.Merge(a.Value, b.Value); !ok {
					return nil, false
				}
			case aIsVar && ast.IsConstant(b.Value):
				root := uf.MakeSet(a.Value)
				if root.constant != nil && !root.constant.Equal(b) {
					return nil, false
				}
				root.constant = b
			case bIsVar && ast.IsConstant(a.Value):
				root := uf.MakeSet(b.Value)
				if root.constant != nil && !root.constant.Equal(a) {
					return nil, false
				}
				root.constant = a
			}
		}
	}

	return uf, true
}

func isNoop(expr *ast.Expr) bool {
	switch t := expr.Terms.(type) {
	case []*ast.Term:
		// A==A can be ignored
		if expr.Operator().Equal(ast.Interned.Refs.Equal) {
			return expr.Operand(0).Equal(expr.Operand(1))
		}
		return false
	case *ast.Term:
		if !ast.IsConstant(t.Value) {
			return false
		}
		return !ast.Boolean(false).Equal(t.Value)
	default:
		// *ast.Every, *ast.Not, *ast.LogicalAnd, *ast.LogicalOr — none are no-ops.
		return false
	}
}

const largerThanAnyRef = 1 << 20

// definednessRank orders values by how much of the definedness they imply: calls
// (which require their ref arguments to be defined) before refs, and longer refs
// before shorter ones.
func definednessRank(v ast.Value) int {
	switch v := v.(type) {
	case ast.Ref:
		return len(v)
	default:
		return largerThanAnyRef
	}
}

func isCall(v ast.Value) bool {
	_, ok := v.(ast.Call)
	return ok
}
