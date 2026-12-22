// Copyright 2017 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/types"
	"github.com/open-policy-agent/opa/v1/util"
)

type varRewriter func(Ref) Ref

// dependentsResolver returns the refs of the rules that (transitively) depend on
// the document(s) at ref.
type dependentsResolver func(Ref) []Ref

// dependenciesResolver returns the rules that ref could refer to, together with
// the rules that they (transitively) depend on.
type dependenciesResolver func(Ref) []*Rule

// typeChecker implements type checking on queries and rules. Errors are
// accumulated on the typeChecker so that a single run can report multiple
// issues.
type typeChecker struct {
	builtins            map[string]*Builtin
	required            *Capabilities
	errs                Errors
	varRewriter         varRewriter
	ss                  *SchemaSet
	allowNet            []string
	input               types.Type
	allowUndefinedFuncs bool
	externalFunc        func(Ref) bool
	schemaTypes         map[string]types.Type
	dependentsResolver  dependentsResolver
	dependencies        dependenciesResolver
	withTargets         *withTargets
	withTrees           map[string]*typeTreeNode
	replacedRules       func() map[*Rule]struct{}
	replaced            map[*Rule]struct{}
	funcRules           func(Ref) []*Rule
	calls               *checkedCalls
	dedupedRefs         map[*Expr][]Ref
	// callArgs is set when checking a function body against the argument
	// types of a call.
	callArgs bool
}

// checkedCalls holds the environments that the bodies of functions were checked
// in, and the results of checking them against the argument types of calls, as
// many calls pass the same types.
type checkedCalls struct {
	envs    map[*Rule]*TypeEnv
	results map[*Rule][]checkedCall
}

type checkedCall struct {
	args    []types.Type
	errs    Errors
	applies bool
}

// newTypeChecker returns a new typeChecker object that has no errors.
func newTypeChecker() *typeChecker {
	return &typeChecker{}
}

func (tc *typeChecker) newEnv(exist *TypeEnv) *TypeEnv {
	if exist != nil {
		env := exist.wrap()
		// The wrapped environment would otherwise inherit exist's checker
		// factory, which may have been built with a different configuration
		// than tc -- the compiler seeds Compiler.TypeEnv from a bare checker,
		// for one. Comprehension bodies are typed lazily through this factory,
		// so it has to reflect the checker that is running now.
		env.newChecker = tc.copyForEnv
		return env
	}
	env := newTypeEnv(tc.copy)
	if tc.input != nil {
		env.tree.Put(InputRootRef, tc.input)
	}
	return env
}

// copyForEnv returns a checker for typing the closures an environment is asked
// about. It drops the required-capabilities accumulator: environments outlive
// the compilation that produced them, and the builtins in those closures are
// already recorded by checkClosures.
func (tc *typeChecker) copyForEnv() *typeChecker {
	return tc.copy().WithRequiredCapabilities(nil).WithDedupedRefs(nil)
}

func (tc *typeChecker) copy() *typeChecker {
	cpy := newTypeChecker().
		WithVarRewriter(tc.varRewriter).
		WithSchemaSet(tc.ss).
		WithSchemaTypes(tc.schemaTypes).
		WithAllowNet(tc.allowNet).
		WithInputType(tc.input).
		WithAllowUndefinedFunctionCalls(tc.allowUndefinedFuncs).
		WithExternalFunctions(tc.externalFunc).
		WithBuiltins(tc.builtins).
		WithDependentsResolver(tc.dependentsResolver).
		WithDependenciesResolver(tc.dependencies).
		WithFunctionRules(tc.funcRules).
		WithRequiredCapabilities(tc.required).
		WithDedupedRefs(tc.dedupedRefs)
	// Closures are checked while CheckTypes runs, and need the rule
	// environments it has recorded.
	cpy.withTargets = tc.withTargets
	cpy.calls = tc.calls
	cpy.callArgs = tc.callArgs
	return cpy
}

func (tc *typeChecker) WithDedupedRefs(refs map[*Expr][]Ref) *typeChecker {
	tc.dedupedRefs = refs
	return tc
}

func (tc *typeChecker) WithRequiredCapabilities(c *Capabilities) *typeChecker {
	tc.required = c
	return tc
}

func (tc *typeChecker) WithBuiltins(builtins map[string]*Builtin) *typeChecker {
	tc.builtins = builtins
	return tc
}

func (tc *typeChecker) WithSchemaSet(ss *SchemaSet) *typeChecker {
	tc.ss = ss
	return tc
}

func (tc *typeChecker) WithSchemaTypes(schemaTypes map[string]types.Type) *typeChecker {
	tc.schemaTypes = schemaTypes
	return tc
}

func (tc *typeChecker) WithAllowNet(hosts []string) *typeChecker {
	tc.allowNet = hosts
	return tc
}

func (tc *typeChecker) WithVarRewriter(f varRewriter) *typeChecker {
	tc.varRewriter = f
	return tc
}

// WithReplacedRules sets the function returning the rules that a with modifier
// replaces somewhere. Their values are not known statically, so empty collections
// in their types are typed as any. It is called at most once, and only if a rule
// has such a type.
func (tc *typeChecker) WithReplacedRules(f func() map[*Rule]struct{}) *typeChecker {
	tc.replacedRules = f
	return tc
}

func (tc *typeChecker) isReplaced(rule *Rule) bool {
	if tc.replacedRules == nil {
		return false
	}
	if tc.replaced == nil {
		tc.replaced = tc.replacedRules()
	}
	_, ok := tc.replaced[rule]
	return ok
}

// WithDependentsResolver sets the function used to look up the rules that depend
// on the document(s) replaced by a with modifier.
func (tc *typeChecker) WithDependentsResolver(f dependentsResolver) *typeChecker {
	tc.dependentsResolver = f
	return tc
}

// WithDependenciesResolver sets the function used to look up the rules that an
// expression with a with modifier depends on. CheckTypes checks the input and
// data targets of the modifier against their schemas.
func (tc *typeChecker) WithDependenciesResolver(f dependenciesResolver) *typeChecker {
	tc.dependencies = f
	return tc
}

// WithFunctionRules sets the function used to look up the rules defining a
// function, so that their bodies can be checked against the argument types of
// calls to it.
func (tc *typeChecker) WithFunctionRules(f func(Ref) []*Rule) *typeChecker {
	tc.funcRules = f
	return tc
}

func (tc *typeChecker) WithInputType(tpe types.Type) *typeChecker {
	tc.input = tpe
	return tc
}

// WithAllowUndefinedFunctionCalls sets the type checker to allow references to undefined functions.
// Additionally, the 'CheckUndefinedFuncs' and 'CheckSafetyRuleBodies' compiler stages are skipped.
func (tc *typeChecker) WithAllowUndefinedFunctionCalls(allow bool) *typeChecker {
	tc.allowUndefinedFuncs = allow
	return tc
}

// WithExternalFunctions sets the type checker to allow calls to functions
// defined outside the modules compiled, see Compiler.WithExternalFunctionCalls.
func (tc *typeChecker) WithExternalFunctions(external func(Ref) bool) *typeChecker {
	tc.externalFunc = external
	return tc
}

// Env returns a type environment for the specified built-ins with any other
// global types configured on the checker. In practice, this is the default
// environment that other statements will be checked against.
func (tc *typeChecker) Env(builtins map[string]*Builtin) *TypeEnv {
	env := tc.newEnv(nil)
	for _, bi := range builtins {
		// The tree only keeps the Values, so skip building a Ref and its Terms
		// (bi.Ref()) for every builtin on every compile.
		part, rest, dotted := strings.Cut(bi.Name, ".")
		node := env.tree.childOrNew(InternedVarValue(part))
		for dotted {
			part, rest, dotted = strings.Cut(rest, ".")
			node = node.childOrNew(InternedValue(part))
		}
		node.value = bi.Decl
	}
	return env
}

// CheckBody runs type checking on the body and returns a TypeEnv if no errors
// are found. The resulting TypeEnv wraps the provided one. The resulting
// TypeEnv will be able to resolve types of vars contained in the body.
func (tc *typeChecker) CheckBody(env *TypeEnv, body Body) (*TypeEnv, Errors) {
	var errors []*Error

	env = tc.newEnv(env)
	vis := newRefChecker(env, tc.varRewriter, tc.dedupedRefs)
	gv := NewGenericVisitor(vis.Visit)

	var withExprs []*Expr
	hasDedupedErrs := false
	for _, bexpr := range body {
		WalkExprs(bexpr, func(expr *Expr) bool {
			exprEnv, exprVis, exprGV := env, vis, gv

			if len(expr.With) > 0 {
				withExprs = append(withExprs, expr)

				if withEnv := tc.withEnv(env, expr); withEnv != env {
					exprEnv = withEnv
					exprVis = newRefChecker(withEnv, tc.varRewriter, tc.dedupedRefs)
					exprGV = NewGenericVisitor(exprVis.Visit)
				}
			}

			if not, ok := expr.Terms.(*Not); ok {
				if err := tc.checkExprWith(exprEnv, expr, 0); err != nil {
					errors = append(errors, err)
				}
				// In a function body checked against call-site argument types,
				// a not block succeeds when its body fails (e.g. missing field),
				// so skip checking not.Body under callArgs.
				if !tc.callArgs {
					_, errs := tc.copy().CheckBody(exprEnv, not.Body)
					errors = append(errors, errs...)
				}
				return true
			}

			closureErrs := tc.checkClosures(exprEnv, expr)
			errors = append(errors, closureErrs...)

			// In a function body checked against the argument types of a call, a
			// negated expression is true if what it negates can't succeed, like
			// not x.field when the argument has no field. Negated calls to
			// functions are still checked, as one that can't succeed is likely a
			// mistake.
			negationHolds := tc.callArgs && expr.IsNegated() && !callsFunction(expr)

			// reset errors from previous iteration
			exprVis.errs = nil
			exprVis.dedupedErrs = nil
			exprGV.Walk(expr)
			if !negationHolds {
				if len(exprVis.dedupedErrs) > 0 {
					hasDedupedErrs = true
					errors = append(errors, exprVis.dedupedErrs...)
				}
				errors = append(errors, exprVis.errs...)
			}

			if err := tc.checkExpr(exprEnv, expr); err != nil {
				hasClosureErrors := len(closureErrs) > 0
				hasRefErrors := len(exprVis.errs) > 0
				// Suppress this error if a more actionable one has occurred. In
				// this case, if an error occurred in a ref or closure contained in
				// this expression, and the error is due to a nil type, then it's
				// likely to be the result of the more specific error.
				skip := negationHolds || ((hasClosureErrors || hasRefErrors) && causedByNilType(err))
				if !skip {
					errors = append(errors, err)
				}
			} else if exprEnv == env {
				if err := tc.checkCallBodies(env, expr); err != nil {
					errors = append(errors, err)
				}
			}
			return true
		})
	}

	errors = append(errors, tc.checkWithTargets(env, withExprs)...)

	if hasDedupedErrs && len(errors) > 1 {
		Errors(errors).Sort()
	}

	tc.err(errors...)
	return env, errors
}

// CheckTypes runs type checking on the rules returns a TypeEnv if no errors
// are found. The resulting TypeEnv wraps the provided one. The resulting
// TypeEnv will be able to resolve types of refs that refer to rules.
func (tc *typeChecker) CheckTypes(env *TypeEnv, sorted []util.T, as *AnnotationSet) (*TypeEnv, Errors) {
	env = tc.newEnv(env)
	if tc.dependencies != nil {
		tc.withTargets = &withTargets{
			resolver: tc.dependencies,
			base:     env,
			envs:     map[*Rule]*TypeEnv{},
			deps:     map[string][]*Rule{},
		}
	}
	if tc.funcRules != nil {
		tc.calls = &checkedCalls{envs: map[*Rule]*TypeEnv{}, results: map[*Rule][]checkedCall{}}
	}
	for _, s := range sorted {
		tc.checkRule(env, as, s.(*Rule))
	}
	// The returned env keeps tc to type closures lazily, which needs none of
	// the recorded environments.
	tc.withTargets = nil
	tc.calls = nil
	tc.dedupedRefs = nil
	tc.errs.Sort()
	return env, tc.errs
}

func (tc *typeChecker) checkClosures(env *TypeEnv, expr *Expr) Errors {
	var result Errors
	WalkClosures(expr, func(x any) bool {
		switch x := x.(type) {
		case *ArrayComprehension:
			_, errs := tc.copy().CheckBody(env, x.Body)
			if len(errs) > 0 {
				result = errs
				return true
			}
		case *SetComprehension:
			_, errs := tc.copy().CheckBody(env, x.Body)
			if len(errs) > 0 {
				result = errs
				return true
			}
		case *ObjectComprehension:
			_, errs := tc.copy().CheckBody(env, x.Body)
			if len(errs) > 0 {
				result = errs
				return true
			}
		}
		return false
	})
	return result
}

func (tc *typeChecker) getSchemaType(schemaAnnot *SchemaAnnotation, rule *Rule) (types.Type, *Error) {
	if tc.schemaTypes == nil {
		tc.schemaTypes = make(map[string]types.Type)
	}

	if len(schemaAnnot.Schema) > 0 {
		if refType, exists := tc.schemaTypes[schemaAnnot.Schema.String()]; exists {
			return refType, nil
		}
	}

	refType, err := processAnnotation(tc.ss, schemaAnnot, rule, tc.allowNet)
	if err != nil {
		return nil, err
	}

	if refType == nil {
		return nil, nil
	}

	// Only add to cache if schema is read from file
	if len(schemaAnnot.Schema) > 0 {
		tc.schemaTypes[schemaAnnot.Schema.String()] = refType
	}

	return refType, nil

}

func (tc *typeChecker) checkRule(env *TypeEnv, as *AnnotationSet, rule *Rule) {
	env = env.wrap()

	schemaAnnots := getRuleAnnotation(as, rule)
	for _, schemaAnnot := range schemaAnnots {
		refType, err := tc.getSchemaType(schemaAnnot, rule)
		if err != nil {
			tc.err(err)
			continue
		}

		ref := schemaAnnot.Path
		// if we do not have a ref or a reftype, we should not evaluate this rule.
		if ref == nil || refType == nil {
			continue
		}

		if err := putSchemaType(env, ref, refType, rule); err != nil {
			tc.err(err)
		}
	}

	if len(schemaAnnots) > 0 && tc.withTargets != nil {
		tc.withTargets.envs[rule] = env
	}
	if tc.calls != nil && len(rule.Head.Args) > 0 {
		tc.calls.envs[rule] = env
	}

	cpy, err := tc.CheckBody(env, rule.Body)
	env = env.next
	path := rule.Ref()

	if len(err) > 0 {
		// if the rule/function contains an error, add it to the type env so
		// that expressions that refer to this rule/function do not encounter
		// type errors.
		env.tree.Put(path, types.A)
		return
	}

	var tpe types.Type

	if len(rule.Head.Args) > 0 {
		for _, arg := range rule.Head.Args {
			// If args are not referred to in body, infer as any.
			WalkTerms(arg, func(t *Term) bool {
				if _, ok := t.Value.(Var); ok && cpy.GetByValue(t.Value) == nil {
					cpy.vars.PutOne(t.Value, types.A)
				}
				return false
			})
		}

		// Construct function type.
		args := make([]types.Type, len(rule.Head.Args))
		for i := range rule.Head.Args {
			args[i] = cpy.GetByValue(rule.Head.Args[i].Value)
		}

		result := cpy.GetByValue(rule.Head.Value.Value)
		if result == nil && (tc.allowUndefinedFuncs || tc.externalFunc != nil) {
			// The value is only unknown because it came out of a call to an
			// undefined function. Recording a function type without a result
			// would make callers look like they pass one argument too many, so
			// fall back to any.
			result = types.A
		}

		tpe = types.NewFunction(args, result)
	} else {
		switch rule.Head.RuleKind() {
		case SingleValue:
			typeV := cpy.GetByValue(rule.Head.Value.Value)
			if !path.IsGround() {
				// e.g. store object[string: whatever] at data.p.q.r, not data.p.q.r[x] or data.p.q.r[x].y[z]
				objPath := path.DynamicSuffix()
				path = path.GroundPrefix()

				var err error
				tpe, err = nestedObject(cpy, objPath, typeV)
				if err != nil {
					tc.err(NewError(TypeErr, rule.Head.Location, "%s", err.Error()))
					tpe = nil
				}
			} else if typeV != nil {
				tpe = typeV
			}
		case MultiValue:
			typeK := cpy.GetByValue(rule.Head.Key.Value)
			if typeK != nil {
				tpe = types.NewSet(typeK)
				if !path.IsGround() {
					objPath := path.DynamicSuffix()
					path = path.GroundPrefix()

					var err error
					tpe, err = nestedObject(cpy, objPath, tpe)
					if err != nil {
						tc.err(NewError(TypeErr, rule.Head.Location, "%s", err.Error()))
						tpe = nil
					}
				}
			}
		}
	}

	if tpe != nil {
		if hasEmptyCollectionType(tpe) && tc.isReplaced(rule) {
			// e.g. `default x := {}`, which tests replace with another value.
			tpe = relaxEmptyCollections(tpe)
		}
		env.tree.Insert(path, tpe, env)
	}
}

// nestedObject creates a nested structure of object types, where each term on path corresponds to a level in the
// nesting. Each term in the path only contributes to the dynamic portion of its corresponding object.
func nestedObject(env *TypeEnv, path Ref, tpe types.Type) (types.Type, error) {
	if len(path) == 0 {
		return tpe, nil
	}

	typeV, err := nestedObject(env, path[1:], tpe)
	if err != nil || typeV == nil {
		return nil, err
	}

	typeK := env.GetByValue(path[0].Value)
	if typeK == nil {
		return nil, nil
	}

	return types.NewObject(nil, types.NewDynamicProperty(typeK, typeV)), nil
}

func (tc *typeChecker) checkExpr(env *TypeEnv, expr *Expr) *Error {
	if err := tc.checkExprWith(env, expr, 0); err != nil {
		return err
	}
	if !expr.IsCall() {
		return nil
	}

	operator := expr.Operator().String()

	// If the type checker wasn't provided with a required capabilities
	// structure then just skip. In some cases, type checking might be run
	// without the need to record what builtins are required.
	if tc.required != nil && tc.builtins != nil {
		if bi, ok := tc.builtins[operator]; ok {
			tc.required.addBuiltinSorted(bi)
		}
	}

	switch operator {
	case Equality.Name:
		return checkExprEq(env, expr)
	case Member.Name, MemberWithKey.Name:
		if err := checkExprMember(env, expr, operator == MemberWithKey.Name); err != nil {
			return err
		}
	}

	return tc.checkExprBuiltin(env, expr)
}

// checkExprMember type checks the `in` operator, whose operands are declared as
// any: what may be found in a collection depends on the collection's own type,
// which a function declaration can't express.
func checkExprMember(env *TypeEnv, expr *Expr, withKey bool) *Error {
	arity := Member.Decl.Arity()
	if withKey {
		arity = MemberWithKey.Decl.Arity()
	}

	args := expr.Operands()
	if len(args) < arity {
		return nil // too few arguments; reported by checkExprBuiltin
	}

	collection := env.GetByValue(args[arity-1].Value)

	// `in` yields false rather than erroring for operands it can't enumerate.
	values := types.Values(collection)
	if values == nil {
		return nil
	}

	if withKey {
		if err := checkExprMemberOperand(env, expr, args[0], types.Keys(collection)); err != nil {
			return err
		}
	}

	return checkExprMemberOperand(env, expr, args[arity-2], values)
}

// checkExprMemberOperand checks that term can occur in the collection being
// searched, inferring the type of untyped terms (e.g. `some x in xs`) as it goes.
func checkExprMemberOperand(env *TypeEnv, expr *Expr, term *Term, tpe types.Type) *Error {
	if tpe == nil || types.Nil(tpe) {
		return nil
	}

	have := env.GetByValue(term.Value)

	// unifies rejects already-typed terms; unify1 infers types for untyped vars
	// and checks the resolved parts of partially typed composites.
	if (!types.Nil(have) && !unifies(have, tpe)) || !unify1(env, term, tpe, false) {
		return &Error{
			Code:     TypeErr,
			Location: expr.Location,
			Message:  "match error",
			Details: &UnificationErrDetail{
				Left:  have,
				Right: tpe,
			},
		}
	}

	return nil
}

func (tc *typeChecker) checkExprBuiltin(env *TypeEnv, expr *Expr) *Error {
	// NOTE(tsandall): undefined functions will have been caught earlier in the
	// compiler. We check for undefined functions before the safety check so
	// that references to non-existent functions result in undefined function
	// errors as opposed to unsafe var errors.
	//
	// We cannot run type checking before the safety check because part of the
	// type checker relies on reordering (in particular for references to local
	// vars).
	name := expr.Operator()
	tpe := env.GetByRef(name)

	if tpe == nil {
		if tc.allowUndefinedFuncs || tc.externalFunc != nil && tc.externalFunc(name) {
			return nil
		}
		return NewError(TypeErr, expr.Location, "undefined function %v", name)
	}

	if t, ok := tpe.(types.Any); ok {
		// A type.Any with a len(0) is created by using types.A , this represents a potential non-local reference
		// This is the exception when checking if the type represents a function
		if len(t) == 0 {
			return nil
		}
	}

	ftpe, ok := tpe.(*types.Function)
	if !ok {
		return NewError(TypeErr, expr.Location, "undefined function %v", name)
	}

	fargs := ftpe.FuncArgs()
	namedFargs := ftpe.NamedFuncArgs()

	if ftpe.Result() != nil {
		fargs.Args = append(fargs.Args, ftpe.Result())
		namedFargs.Args = append(namedFargs.Args, ftpe.NamedResult())
	}

	args := expr.Operands()

	if len(args) > len(fargs.Args) && fargs.Variadic == nil {
		return newArgError(expr.Location, name, "too many arguments", getArgTypes(env, args), namedFargs)
	}

	if len(args) < len(ftpe.FuncArgs().Args) {
		return newArgError(expr.Location, name, "too few arguments", getArgTypes(env, args), namedFargs)
	}

	pre := getArgTypes(env, args)

	for i := range args {
		// Check that pre-existing argument types are compatible with the expected types.
		// Catching that case here avoids false negatives for builtins like sum([1, a]) where a is known to be a string.
		if pre[i] != nil && !types.Nil(pre[i]) && !unifies(pre[i], fargs.Arg(i)) {
			return newArgError(expr.Location, name, "invalid argument(s)", pre, namedFargs)
		}

		// unify1 infers types for untyped variables and checks resolved parts (constants, refs) inside partially-typed composites.
		// The unifies pre-check above is skipped when the argument contains untyped variables,
		// so unify1 is still needed to catch those errors.
		if !unify1(env, args[i], fargs.Arg(i), false) {
			post := make([]types.Type, len(args))
			for i := range args {
				post[i] = env.GetByValue(args[i].Value)
			}
			return newArgError(expr.Location, name, "invalid argument(s)", post, namedFargs)
		}
	}

	return nil
}

// checkCallBodies checks the bodies of the function that expr calls against the
// types of the arguments passed. These can be more precise than the types
// inferred for the parameters, which only reflect how the bodies use them, e.g.
// when an argument has a schema type. The definitions of a function are
// alternatives, so an error is only returned if none of them can succeed. Those
// that aren't meant to handle the types passed, like one checking is_object(x)
// when a string is passed, are left out.
func (tc *typeChecker) checkCallBodies(env *TypeEnv, expr *Expr) *Error {
	if tc.calls == nil || !expr.IsCall() {
		return nil
	}

	name := expr.Operator()
	if !name.HasPrefix(DefaultRootRef) {
		return nil
	}

	ftpe, ok := env.GetByRef(name).(*types.Function)
	if !ok {
		return nil
	}

	params := ftpe.FuncArgs().Args
	operands := expr.Operands()
	if len(operands) < len(params) {
		return nil
	}

	args := make([]types.Type, len(params))
	refined := false
	for i := range params {
		args[i] = env.GetByValue(operands[i].Value)
		if args[i] == nil || types.Nil(args[i]) {
			args[i] = params[i]
		} else if !refined {
			refined = types.Compare(args[i], params[i]) != 0 && types.Compare(args[i], types.A) != 0
		}
	}
	if !refined {
		return nil
	}

	var errs Errors
	for _, rule := range tc.funcRules(name) {
		for r := rule; r != nil; r = r.Else {
			ruleErrs, applies := tc.checkCallBody(r, args)
			if !applies {
				continue
			}
			if len(ruleErrs) == 0 {
				return nil
			}
			errs = append(errs, ruleErrs...)
		}
	}
	if len(errs) == 0 {
		return nil
	}

	return newCallError(expr.Location, name, errs)
}

// checkCallBody checks the body of rule, a function definition, with its
// parameters typed as args, and returns the errors found. It returns false if
// the definition doesn't apply to args, as its head doesn't match them, or a
// type check in its body rejects them.
func (tc *typeChecker) checkCallBody(rule *Rule, args []types.Type) (Errors, bool) {
	for _, c := range tc.calls.results[rule] {
		if slices.EqualFunc(c.args, args, func(a, b types.Type) bool { return types.Compare(a, b) == 0 }) {
			return c.errs, c.applies
		}
	}

	env, ok := tc.calls.envs[rule]
	if !ok {
		return nil, true
	}
	env = env.wrap()

	var errs Errors
	applies := true
	for i, arg := range rule.Head.Args {
		if applies = unify1(env, arg, args[i], false); !applies {
			break
		}
	}
	if applies {
		// The builtins called were recorded when the function was first checked.
		checker := tc.copy().WithRequiredCapabilities(nil)
		checker.callArgs = true
		env, errs = checker.CheckBody(env, rule.Body)
		if applies = !typeGuardFails(env, rule.Body); !applies {
			errs = nil
		}
	}

	tc.calls.results[rule] = append(tc.calls.results[rule], checkedCall{args: args, errs: errs, applies: applies})

	return errs, applies
}

// callsFunction reports whether expr is a call to a function defined in policy.
// A call in a not block, as with future.keywords.not, doesn't count, as a field
// missing from its arguments makes the block true at runtime.
func callsFunction(expr *Expr) bool {
	return expr.IsCall() && expr.Operator().HasPrefix(DefaultRootRef)
}

// typeGuards maps the built-in functions that check the type of a value to the
// name of that type.
var typeGuards = map[string]string{
	IsArray.Name:   "array",
	IsBoolean.Name: "boolean",
	IsNull.Name:    "null",
	IsNumber.Name:  "number",
	IsObject.Name:  "object",
	IsSet.Name:     "set",
	IsString.Name:  "string",
}

// typeGuardFails reports whether body has a check on the type of a value that
// the type of the value in env can never pass. Only these checks, and their
// negations with not, are recognized as top-level expressions of body:
//
//   - is_object(x), and the other is_<type> built-in functions
//   - type_name(x) compared to a string with ==, = or !=, also through
//     t := type_name(x)
//   - x != null
//
// Checks inside comprehensions or every, made through another function, or
// written differently, like type_name(x) in {"object", "array"},
// is_object(x) == true or type_name(x) == t, aren't recognized. Definitions
// using them are checked against types they aren't meant to handle.
func typeGuardFails(env *TypeEnv, body Body) bool {
	// The values that the outputs of type_name calls are the type names of.
	var typeNames map[Var]*Term
	typeNameOf := func(t *Term) *Term {
		if v, ok := t.Value.(Var); ok {
			return typeNames[v]
		}
		return nil
	}

	for _, expr := range body {
		if !expr.IsCall() {
			continue
		}

		name := expr.Operator().String()
		operands := expr.Operands()

		if typeName, ok := typeGuards[name]; ok {
			if len(operands) == 1 && typeCheckFails(env, operands[0], typeName, expr.Negated) {
				return true
			}
			continue
		}

		if len(operands) != 2 {
			continue
		}

		switch name {
		case TypeNameBuiltin.Name:
			if v, ok := operands[1].Value.(Var); ok {
				if typeNames == nil {
					typeNames = map[Var]*Term{}
				}
				typeNames[v] = operands[0]
			}
		case Equality.Name, Equal.Name, NotEqual.Name:
			negated := expr.Negated != (name == NotEqual.Name)
			// Comparing x to null with == or = types x as null rather than
			// checking it, so only != is a check.
			if name == NotEqual.Name {
				if x := comparedToNull(operands); x != nil {
					if typeCheckFails(env, x, "null", negated) {
						return true
					}
					continue
				}
			}

			x, other := typeNameOf(operands[0]), operands[1]
			if x == nil {
				x, other = typeNameOf(operands[1]), operands[0]
			}
			if x == nil {
				continue
			}
			switch s := other.Value.(type) {
			case String:
				if typeCheckFails(env, x, string(s), negated) {
					return true
				}
			case Var:
				// t := type_name(x) assigns the output of type_name to t.
				if name == Equality.Name && !expr.Negated {
					typeNames[s] = x
				}
			}
		}
	}

	return false
}

// comparedToNull returns the operand compared to null, or nil if neither operand
// is null.
func comparedToNull(operands []*Term) *Term {
	if _, ok := operands[1].Value.(Null); ok {
		return operands[0]
	}
	if _, ok := operands[0].Value.(Null); ok {
		return operands[1]
	}
	return nil
}

// typeCheckFails reports whether the type of x in env is never typeName, or
// always typeName if negated.
func typeCheckFails(env *TypeEnv, x *Term, typeName string, negated bool) bool {
	names := typeNamesOf(env.GetByValue(x.Value))
	if names == nil {
		return false
	}
	if negated {
		return !slices.ContainsFunc(names, func(n string) bool { return n != typeName })
	}
	return !slices.Contains(names, typeName)
}

// typeNamesOf returns the names of the types, as returned by type_name, that
// values of tpe can have, or nil if they can have any type.
func typeNamesOf(tpe types.Type) []string {
	switch t := tpe.(type) {
	case types.Any:
		var names []string
		for _, t := range t {
			n := typeNamesOf(t)
			if n == nil {
				return nil
			}
			names = append(names, n...)
		}
		return names
	case *types.NamedType:
		return typeNamesOf(t.Type)
	case *types.Recursive:
		return typeNamesOf(t.Unwrap())
	case types.Null:
		return []string{"null"}
	case types.Boolean:
		return []string{"boolean"}
	case types.Number:
		return []string{"number"}
	case types.String:
		return []string{"string"}
	case *types.Array:
		return []string{"array"}
	case *types.Object:
		return []string{"object"}
	case *types.Set:
		return []string{"set"}
	}
	return nil
}

func checkExprEq(env *TypeEnv, expr *Expr) *Error {
	ops := expr.Operands()
	num := len(ops)

	if num < Equality.Decl.Arity() {
		pre := getArgTypes(env, ops)
		return newArgError(expr.Location, expr.Operator(), "too few arguments", pre, Equality.Decl.FuncArgs())
	}

	if Equality.Decl.Arity() < num {
		pre := getArgTypes(env, ops)
		return newArgError(expr.Location, expr.Operator(), "too many arguments", pre, Equality.Decl.FuncArgs())
	}

	a, b := expr.Operand(0), expr.Operand(1)
	typeA, typeB := env.GetByValue(a.Value), env.GetByValue(b.Value)

	if !unify2(env, a, typeA, b, typeB) {
		err := NewError(TypeErr, expr.Location, "match error")
		err.Details = &UnificationErrDetail{
			Left:  typeA,
			Right: typeB,
		}
		return err
	}

	return nil
}

// withTargets is what checking the input and data targets of with modifiers
// needs, while CheckTypes runs. The copies of a typeChecker share it.
type withTargets struct {
	resolver dependenciesResolver
	base     *TypeEnv           // environment of the rules without schema annotations
	envs     map[*Rule]*TypeEnv // environments of the rules with schema annotations
	deps     map[string][]*Rule // resolver results, by ref
}

// env returns the environment that rule was checked in.
func (w *withTargets) env(rule *Rule) *TypeEnv {
	if env, ok := w.envs[rule]; ok {
		return env
	}
	return w.base
}

// dependencies returns the rules that exprs depend on, ordered by location. It
// follows the refs in their terms and in the values of their with modifiers: a
// function that replaces another runs under the same modifiers, so it can read
// the replaced documents too. The result may be a cached slice, which must not
// be modified.
func (w *withTargets) dependencies(exprs []*Expr) []*Rule {
	byLocation := func(a, b *Rule) int {
		return a.Location.Compare(b.Location)
	}
	var lists [][]*Rule
	visit := func(ref Ref) bool {
		if !ref.HasPrefix(DefaultRootRef) {
			return false
		}
		key := ref.String()
		deps, ok := w.deps[key]
		if !ok {
			deps = w.resolver(ref)
			slices.SortFunc(deps, byLocation)
			w.deps[key] = deps
		}
		lists = append(lists, deps)
		return false
	}
	for _, expr := range exprs {
		WalkRefs(&Expr{Terms: expr.Terms}, visit)
		for _, with := range expr.With {
			WalkRefs(with.Value, visit)
		}
	}
	if len(lists) == 1 {
		return lists[0]
	}
	var rules []*Rule
	seen := map[*Rule]struct{}{}
	for _, deps := range lists {
		for _, rule := range deps {
			if _, ok := seen[rule]; !ok {
				seen[rule] = struct{}{}
				rules = append(rules, rule)
			}
		}
	}
	slices.SortFunc(rules, byLocation)
	return rules
}

// checkWithTargets returns an error for each input or data target of a with
// modifier in exprs, the expressions of a body, that a schema rules out and no
// schema defines. The schemas are those of the rule the body belongs to, and of
// the rules that the modified expressions depend on: these read the replaced
// document, and each can have its own schema.
func (tc *typeChecker) checkWithTargets(env *TypeEnv, exprs []*Expr) Errors {
	if tc.withTargets == nil {
		return nil
	}

	var errs Errors
	for i, expr := range exprs {
		for _, w := range expr.With {
			target, ok := w.Target.Value.(Ref)
			if !ok || !RootDocumentNames.Contains(target[0]) {
				continue
			}
			// checkExprWith checks function targets.
			if _, ok := env.GetByRef(target).(*types.Function); ok {
				continue
			}
			// Only the ground prefix is checked, to not bind the types of any
			// variables in the target. A root document is always defined.
			ref := target.GroundPrefix()
			if len(ref) == 1 {
				continue
			}
			// The expressions that the compiler splits an expression into share
			// its with modifiers. Each modifier is checked once, for all of them.
			if slices.ContainsFunc(exprs[:i], func(e *Expr) bool { return slices.Contains(e.With, w) }) {
				continue
			}
			var modified []*Expr
			for _, e := range exprs[i:] {
				if slices.Contains(e.With, w) {
					modified = append(modified, e)
				}
			}
			if err := tc.checkWithTarget(env, ref, modified); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// checkWithTarget returns an error if a schema rules out the with target ref of
// exprs, and the target is neither defined by another schema nor referred to by
// a rule without one. See checkWithTargets.
func (tc *typeChecker) checkWithTarget(env *TypeEnv, ref Ref, exprs []*Expr) *Error {
	defined, err := tc.withTargetDefined(env, ref)
	if defined {
		return nil
	}

	rules := tc.withTargets.dependencies(exprs)
	checked := map[*TypeEnv]struct{}{}
	for _, rule := range rules {
		ruleEnv := tc.withTargets.env(rule)
		if _, ok := checked[ruleEnv]; ok {
			continue
		}
		checked[ruleEnv] = struct{}{}
		ruleDefined, ruleErr := tc.withTargetDefined(ruleEnv, ref)
		if ruleDefined {
			return nil
		}
		if err == nil {
			err = ruleErr
		}
	}
	if err == nil {
		return nil
	}

	// A rule without a schema for the target may still read it.
	for _, expr := range exprs {
		if refersTo(&Expr{Terms: expr.Terms}, ref) {
			return nil
		}
		for _, w := range expr.With {
			if refersTo(w.Value, ref) {
				return nil
			}
		}
	}
	for _, rule := range rules {
		if refersTo(rule, ref) {
			return nil
		}
	}
	return err
}

// withTargetDefined returns an error if env rules out the with target ref, and
// otherwise whether env has a type for ref, for a prefix of it or for something
// below it.
func (tc *typeChecker) withTargetDefined(env *TypeEnv, ref Ref) (bool, *Error) {
	rc := newRefChecker(env, tc.varRewriter, nil)
	if err := rc.checkRef(env, env.tree, ref, 0); err != nil {
		return false, err
	}
	// Like checkRef, go to the next environment only if a node is missing
	// before a type is found.
	for curr := env; curr != nil; curr = curr.next {
		node := curr.tree
		for i := 0; node != nil && !node.Leaf() && i < len(ref); i++ {
			node = node.Child(ref[i].Value)
		}
		if node != nil {
			return true, nil
		}
	}
	return false, nil
}

// refersTo reports whether x has a ref to ref, to a prefix of it or to something
// below it.
func refersTo(x any, ref Ref) bool {
	found := false
	WalkRefs(x, func(r Ref) bool {
		prefix := r.GroundPrefix()
		found = found || prefix.HasPrefix(ref) || ref.HasPrefix(prefix)
		return found
	})
	return found
}

// withEnv returns the TypeEnv to check expr against, where the documents its
// with modifiers replace can also have the type of their replacement value, and
// the rules depending on those documents are widened to any.
func (tc *typeChecker) withEnv(env *TypeEnv, expr *Expr) *TypeEnv {
	cpy := env
	targets := make([]Ref, 0, len(expr.With))
	targetTypes := make([]types.Type, 0, len(expr.With))

	for _, w := range expr.With {
		target, ok := w.Target.Value.(Ref)
		if !ok {
			continue
		}

		targetType := env.GetByRef(target)

		// Keeping the declaration of a replaced function allows its arity to be
		// checked against the replacement.
		_, isFunc := targetType.(*types.Function)

		if tree := tc.relaxedDependents(target, isFunc); tree != nil {
			layer := cpy.wrapWith()
			// Shared with every other expression replacing this target.
			layer.tree = tree
			cpy = layer
		}

		if !isFunc {
			// A number in the target indexes into an array, which the type tree
			// cannot represent (the number would become an object key). Type the
			// array being modified as any instead.
			if i := slices.IndexFunc(target[1:], func(t *Term) bool {
				_, ok := t.Value.(Number)
				return ok
			}); i >= 0 {
				targets = append(targets, target[:i+1].GroundPrefix())
				targetTypes = append(targetTypes, types.A)
				continue
			}

			// A non-ground target replaces an unknown part of the document, so
			// nothing more specific than any can be said about its prefix.
			tpe := types.A
			if target.IsGround() && targetType != nil {
				// Or returns nil if only one of the two is a function.
				if valueType := env.GetByValue(w.Value.Value); valueType != nil {
					if or := types.Or(targetType, valueType); or != nil {
						tpe = or
					}
				}
			}
			targets = append(targets, target.GroundPrefix())
			targetTypes = append(targetTypes, tpe)
		}
	}

	if len(targets) == 0 {
		return cpy
	}

	// Wrapped last, so that a replaced document keeps the type of its
	// replacement value even if another modifier replaces one of its dependencies.
	cpy = cpy.wrapWith()
	for i := range targets {
		cpy.tree.Put(targets[i], targetTypes[i])
	}

	return cpy
}

// relaxedDependents returns a cached type tree where the rules affected by
// replacing the document(s) at target are typed as any, or nil if there are none.
func (tc *typeChecker) relaxedDependents(target Ref, isFunc bool) *typeTreeNode {
	if tc.dependentsResolver == nil {
		return nil
	}

	key := target.String()
	if isFunc {
		key = "f:" + key
	}

	if tree, ok := tc.withTrees[key]; ok {
		return tree
	}

	var tree *typeTreeNode
	for _, ref := range tc.dependentsResolver(target) {
		if isFunc && ref.Equal(target) {
			continue
		}
		if tree == nil {
			tree = newTypeTree()
		}
		tree.Put(ref, types.A)
	}

	if tc.withTrees == nil {
		tc.withTrees = map[string]*typeTreeNode{}
	}
	tc.withTrees[key] = tree

	return tree
}

func (tc *typeChecker) checkExprWith(env *TypeEnv, expr *Expr, i int) *Error {
	if i == len(expr.With) {
		return nil
	}

	target, value := expr.With[i].Target, expr.With[i].Value
	targetType, valueType := env.GetByValue(target.Value), env.GetByValue(value.Value)

	if t, ok := targetType.(*types.Function); ok { // built-in function replacement
		switch v := valueType.(type) {
		case *types.Function: // ...by function
			if !unifies(targetType, valueType) {
				return newArgError(expr.With[i].Loc(), target.Value.(Ref), "arity mismatch", v.FuncArgs().Args, t.NamedFuncArgs())
			}
		default: // ... by value, nothing to check
		}
	}

	return tc.checkExprWith(env, expr, i+1)
}

func unify2(env *TypeEnv, a *Term, typeA types.Type, b *Term, typeB types.Type) bool {
	nilA := types.Nil(typeA)
	nilB := types.Nil(typeB)

	if nilA && !nilB {
		return unify1(env, a, typeB, false)
	} else if nilB && !nilA {
		return unify1(env, b, typeA, false)
	} else if !nilA && !nilB {
		return unifies(typeA, typeB)
	}

	switch a.Value.(type) {
	case *Array:
		return unify2Array(env, a, b)
	case *object:
		return unify2Object(env, a, b)
	case Var:
		switch b.Value.(type) {
		case Var:
			return unify1(env, a, types.A, false) && unify1(env, b, env.GetByValue(a.Value), false)
		case *Array:
			return unify2Array(env, b, a)
		case *object:
			return unify2Object(env, b, a)
		case Ref:
			return unify1(env, a, types.A, false)
		}
	case Ref:
		if _, ok := b.Value.(Var); ok {
			return unify1(env, b, types.A, false)
		}
	}

	// When one side is a Var with no type and the other has partial type
	// info (e.g. a comprehension with some undetermined components),
	// assign the known structure to the Var.
	if _, ok := a.Value.(Var); ok && typeA == nil && typeB != nil {
		return unify1(env, a, typeB, false)
	}
	if _, ok := b.Value.(Var); ok && typeB == nil && typeA != nil {
		return unify1(env, b, typeA, false)
	}

	return false
}

func unify2Array(env *TypeEnv, a *Term, b *Term) bool {
	arr := a.Value.(*Array)
	switch bv := b.Value.(type) {
	case *Array:
		if arr.Len() == bv.Len() {
			for i := range arr.Len() {
				if !unify2(env, arr.Elem(i), env.GetByValue(arr.Elem(i).Value), bv.Elem(i), env.GetByValue(bv.Elem(i).Value)) {
					return false
				}
			}
			return true
		}
	case Var:
		return unify1(env, a, types.A, false) && unify1(env, b, env.GetByValue(a.Value), false)
	}
	return false
}

func unify2Object(env *TypeEnv, a *Term, b *Term) bool {
	obj := a.Value.(Object)
	switch bv := b.Value.(type) {
	case *object:
		cv := obj.Intersect(bv)
		if obj.Len() == bv.Len() && bv.Len() == len(cv) {
			for i := range cv {
				if !unify2(env, cv[i][1], env.GetByValue(cv[i][1].Value), cv[i][2], env.GetByValue(cv[i][2].Value)) {
					return false
				}
			}
			return true
		}
	case Var:
		return unify1(env, a, types.A, false) && unify1(env, b, env.GetByValue(a.Value), false)
	}
	return false
}

// unify1 walks into a term's structure (arrays, objects, sets, vars), checks
// compatibility against the expected type, and infers types for variables by
// assigning them in env. It uses unifies internally for leaf checks.
func unify1(env *TypeEnv, term *Term, tpe types.Type, union bool) bool {
	switch v := term.Value.(type) {
	case *Array:
		switch tpe := tpe.(type) {
		case *types.Array:
			return unify1Array(env, v, tpe, union)
		case *types.Recursive:
			if arr, ok := tpe.Unwrap().(*types.Array); ok {
				return unify1Array(env, v, arr, union)
			}
			return false
		case types.Any:
			if types.Compare(tpe, types.A) == 0 {
				for i := range v.Len() {
					unify1(env, v.Elem(i), types.A, true)
				}
				return true
			}
			unifies := false
			for i := range tpe {
				unifies = unify1(env, term, tpe[i], true) || unifies
			}
			return unifies
		}
		return false
	case *object:
		switch tpe := tpe.(type) {
		case *types.Object:
			return unify1Object(env, v, tpe, union)
		case *types.Recursive:
			if obj, ok := tpe.Unwrap().(*types.Object); ok {
				return unify1Object(env, v, obj, union)
			}
			return false
		case types.Any:
			if types.Compare(tpe, types.A) == 0 {
				v.Foreach(func(key, value *Term) {
					unify1(env, key, types.A, true)
					unify1(env, value, types.A, true)
				})
				return true
			}
			unifies := false
			for i := range tpe {
				unifies = unify1(env, term, tpe[i], true) || unifies
			}
			return unifies
		}
		return false
	case *set:
		switch tpe := tpe.(type) {
		case *types.Set:
			return unify1Set(env, v, tpe, union)
		case types.Any:
			if types.Compare(tpe, types.A) == 0 {
				v.Foreach(func(elem *Term) {
					unify1(env, elem, types.A, true)
				})
				return true
			}
			unifies := false
			for i := range tpe {
				unifies = unify1(env, term, tpe[i], true) || unifies
			}
			return unifies
		}
		return false
	case Ref, *ArrayComprehension, *ObjectComprehension, *SetComprehension:
		return unifies(env.GetByValue(v), tpe)
	case Var:
		if !union {
			if exist := env.GetByValue(term.Value); exist != nil {
				return unifies(exist, tpe)
			}
			env.vars.PutOne(term.Value, tpe)
		} else {
			env.vars.PutOne(term.Value, types.Or(env.GetByValue(term.Value), tpe))
		}
		return true
	default:
		if !IsConstant(v) {
			panic("unreachable")
		}
		return unifies(env.GetByValue(term.Value), tpe)
	}
}

func unify1Array(env *TypeEnv, val *Array, tpe *types.Array, union bool) bool {
	if val.Len() != tpe.Len() && tpe.Dynamic() == nil {
		return false
	}
	for i := range val.Len() {
		if !unify1(env, val.Elem(i), tpe.Select(i), union) {
			return false
		}
	}
	return true
}

func unify1Object(env *TypeEnv, val Object, tpe *types.Object, union bool) bool {
	if val.Len() != tpe.Len() && tpe.DynamicValue() == nil {
		return false
	}
	obj := objectFromObject(val)
	stop := obj.Until(func(k, v *Term) bool {
		if IsConstant(k.Value) {
			if child := selectConstant(tpe, k); child != nil {
				if !unify1(env, v, child, union) {
					return true
				}
			} else {
				return true
			}
		} else {
			// Inferring type of value under dynamic key would involve unioning
			// with all property values of tpe whose keys unify. For now, type
			// these values as Any. We can investigate stricter inference in
			// the future.
			unify1(env, v, types.A, union)
		}
		return false
	})
	return !stop
}

func unify1Set(env *TypeEnv, val *set, tpe *types.Set, union bool) bool {
	of := types.Values(tpe)
	return !val.Until(func(elem *Term) bool {
		return !unify1(env, elem, of, union)
	})
}

func (tc *typeChecker) err(errors ...*Error) {
	tc.errs = append(tc.errs, errors...)
}

type refChecker struct {
	env         *TypeEnv
	errs        Errors
	dedupedErrs Errors
	varRewriter varRewriter
	dedupedRefs map[*Expr][]Ref
}

func rewriteVarsNop(node Ref) Ref {
	return node
}

func newRefChecker(env *TypeEnv, f varRewriter, dedupedRefs map[*Expr][]Ref) *refChecker {
	if f == nil {
		f = rewriteVarsNop
	}

	return &refChecker{
		env:         env,
		varRewriter: f,
		dedupedRefs: dedupedRefs,
	}
}

func (rc *refChecker) checkDedupedRef(ref Ref) {
	if err := rc.checkApply(rc.env, ref); err != nil {
		rc.dedupedErrs = append(rc.dedupedErrs, err)
		return
	}
	if err := rc.checkRef(rc.env, rc.env.tree, ref, 0); err != nil {
		rc.dedupedErrs = append(rc.dedupedErrs, err)
	}
}

func (rc *refChecker) Visit(x any) bool {
	switch x := x.(type) {
	case *ArrayComprehension, *ObjectComprehension, *SetComprehension:
		return true
	case *Expr:
		for _, ref := range rc.dedupedRefs[x] {
			rc.checkDedupedRef(ref)
		}
		switch terms := x.Terms.(type) {
		case []*Term:
			vis := NewGenericVisitor(rc.Visit)
			for i := 1; i < len(terms); i++ {
				vis.Walk(terms[i])
			}
			return true
		case *Term:
			NewGenericVisitor(rc.Visit).Walk(terms)
			return true
		case *Not:
			NewGenericVisitor(rc.Visit).Walk(terms.Body)
			return true
		}
	case Ref:
		if err := rc.checkApply(rc.env, x); err != nil {
			rc.errs = append(rc.errs, err)
			return true
		}
		if err := rc.checkRef(rc.env, rc.env.tree, x, 0); err != nil {
			rc.errs = append(rc.errs, err)
		}
	}
	return false
}

func (rc *refChecker) checkApply(curr *TypeEnv, ref Ref) *Error {
	if tpe, ok := curr.GetByRef(ref).(*types.Function); ok {
		// NOTE(sr): We don't support first-class functions, except for `with`.
		return newRefErrUnsupported(ref[0].Location, rc.varRewriter(ref), len(ref)-1, tpe)
	}

	return nil
}

func (rc *refChecker) checkRef(curr *TypeEnv, node *typeTreeNode, ref Ref, idx int) *Error {
	if idx == len(ref) {
		return nil
	}

	head := ref[idx]

	// NOTE(sr): as long as package statements are required, this isn't possible:
	// the shortest possible rule ref is data.a.b (b is idx 2), idx 1 and 2 need to
	// be strings or vars.
	if idx == 1 || idx == 2 {
		switch head.Value.(type) {
		case Var, String: // OK
		default:
			have := rc.env.GetByValue(head.Value)
			return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, have, types.S, getOneOfForNode(node))
		}
	}

	if _, ok := head.Value.(Var); ok && idx != 0 {
		tpe := types.Keys(rc.env.getRefRecExtent(node))
		if exist := rc.env.GetByValue(head.Value); exist != nil {
			if !unifies(tpe, exist) {
				return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, exist, tpe, getOneOfForNode(node))
			}
		} else {
			rc.env.vars.PutOne(head.Value, tpe)
		}
	}

	child := node.Child(head.Value)
	if child == nil {
		// NOTE(sr): idx is reset on purpose: we start over
		switch {
		case curr.next != nil:
			next := curr.next
			return rc.checkRef(next, next.tree, ref, 0)

		case RootDocumentNames.Contains(ref[0]):
			if idx != 0 {
				node.Children().Iter(func(_ Value, child *typeTreeNode) bool {
					_ = rc.checkRef(curr, child, ref, idx+1) // ignore error
					return false
				})
				return nil
			}
			return rc.checkRefLeaf(types.A, ref, 1)

		default:
			return rc.checkRefLeaf(types.A, ref, 0)
		}
	}

	if child.Leaf() {
		return rc.checkRefLeaf(child.Value(), ref, idx+1)
	}

	return rc.checkRef(curr, child, ref, idx+1)
}

func (rc *refChecker) checkRefLeaf(tpe types.Type, ref Ref, idx int) *Error {
	if idx == len(ref) {
		return nil
	}

	head := ref[idx]

	if isEmptyCollectionType(tpe) {
		// The collection has no members at all, so a constant key can never
		// match and is reported like any other missing key. Iterating with a
		// non-constant key is valid and simply yields nothing, as is common for
		// collections that are empty at the moment.
		if IsScalar(head.Value) {
			return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, nil, nil, nil)
		}
		if v, ok := head.Value.(Var); ok {
			exist := rc.env.GetByValue(v)
			if exist == nil {
				rc.env.vars.PutOne(v, types.A)
			} else if keys := types.Keys(tpe); keys != nil && !unifies(exist, keys) {
				// Only arrays constrain their keys: objects and sets accept any.
				return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, exist, keys, nil)
			}
		}
		return nil
	}

	keys := types.Keys(tpe)
	if keys == nil {
		return newRefErrUnsupported(ref[0].Location, rc.varRewriter(ref), idx-1, tpe)
	}

	switch value := head.Value.(type) {

	case Var:
		if exist := rc.env.GetByValue(head.Value); exist != nil {
			if !unifies(exist, keys) {
				return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, exist, keys, getOneOfForType(tpe))
			}
		} else {
			rc.env.vars.PutOne(head.Value, types.Keys(tpe))
		}

	case Ref:
		if exist := rc.env.GetByRef(value); exist != nil {
			if !unifies(exist, keys) {
				return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, exist, keys, getOneOfForType(tpe))
			}
		}

	case *Array, Object, Set:
		if !unify1(rc.env, head, keys, false) {
			return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, rc.env.Get(head), keys, nil)
		}

	default:
		child := selectConstant(tpe, head)
		if child == nil {
			if arr, ok := unwrapCollectionType(tpe).(*types.Array); ok && arr.Dynamic() == nil {
				if n, ok := value.(Number); ok {
					if index, ok := n.Int(); ok && (index < 0 || index >= arr.Len()) {
						return newRefErrIndexOutOfBounds(ref[0].Location, rc.varRewriter(ref), idx, index, arr.Len())
					}
				}
			}
			return newRefErrInvalid(ref[0].Location, rc.varRewriter(ref), idx, nil, types.Keys(tpe), getOneOfForType(tpe))
		}
		return rc.checkRefLeaf(child, ref, idx+1)
	}

	return rc.checkRefLeaf(types.Values(tpe), ref, idx+1)
}

// isEmptyCollectionType returns true if tpe is the type of a collection that
// can hold nothing: an object with neither static nor dynamic properties, an
// array with no items, or a set with no element type.
func isEmptyCollectionType(tpe types.Type) bool {
	switch tpe := unwrapCollectionType(tpe).(type) {
	case *types.Object:
		return len(tpe.StaticProperties()) == 0 && tpe.DynamicProperties() == nil
	case *types.Array:
		return tpe.Len() == 0 && tpe.Dynamic() == nil
	case *types.Set:
		return tpe.Of() == nil
	}
	return false
}

// hasEmptyCollectionType returns true if tpe is, or contains, an empty collection type.
func hasEmptyCollectionType(tpe types.Type) bool {
	if isEmptyCollectionType(tpe) {
		return true
	}
	switch tpe := tpe.(type) {
	case *types.Object:
		for _, p := range tpe.StaticProperties() {
			if hasEmptyCollectionType(p.Value) {
				return true
			}
		}
		if dp := tpe.DynamicProperties(); dp != nil {
			return hasEmptyCollectionType(dp.Value)
		}
	case *types.Array:
		for i := range tpe.Len() {
			if hasEmptyCollectionType(tpe.Select(i)) {
				return true
			}
		}
		return tpe.Dynamic() != nil && hasEmptyCollectionType(tpe.Dynamic())
	case *types.Set:
		return tpe.Of() != nil && hasEmptyCollectionType(tpe.Of())
	case types.Any:
		return slices.ContainsFunc(tpe, hasEmptyCollectionType)
	}
	return false
}

// relaxEmptyCollections returns tpe with every empty collection type, however
// deeply nested, replaced by any.
func relaxEmptyCollections(tpe types.Type) types.Type {
	if isEmptyCollectionType(tpe) {
		return types.A
	}
	switch tpe := tpe.(type) {
	case *types.Object:
		static := make([]*types.StaticProperty, 0, len(tpe.StaticProperties()))
		for _, p := range tpe.StaticProperties() {
			static = append(static, types.NewStaticProperty(p.Key, relaxEmptyCollections(p.Value)))
		}
		var dynamic *types.DynamicProperty
		if dp := tpe.DynamicProperties(); dp != nil {
			dynamic = types.NewDynamicProperty(dp.Key, relaxEmptyCollections(dp.Value))
		}
		return types.NewObject(static, dynamic)
	case *types.Array:
		static := make([]types.Type, tpe.Len())
		for i := range static {
			static[i] = relaxEmptyCollections(tpe.Select(i))
		}
		var dynamic types.Type
		if tpe.Dynamic() != nil {
			dynamic = relaxEmptyCollections(tpe.Dynamic())
		}
		return types.NewArray(static, dynamic)
	case *types.Set:
		return types.NewSet(relaxEmptyCollections(tpe.Of()))
	case types.Any:
		members := make([]types.Type, len(tpe))
		for i, m := range tpe {
			members[i] = relaxEmptyCollections(m)
		}
		return types.NewAny(members...)
	}
	return tpe
}

func unwrapCollectionType(tpe types.Type) types.Type {
	if named, ok := tpe.(*types.NamedType); ok {
		tpe = named.Type
	}
	if rec, ok := tpe.(*types.Recursive); ok {
		tpe = rec.Unwrap()
	}
	return tpe
}

// unifies checks whether two types are compatible with each other.
func unifies(a, b types.Type) bool {

	if a == nil || b == nil {
		return false
	}

	// Unwrap recursive types so they compare as their underlying type.
	if r, ok := a.(*types.Recursive); ok {
		a = r.Unwrap()
	}
	if r, ok := b.(*types.Recursive); ok {
		b = r.Unwrap()
	}

	anyA, ok1 := a.(types.Any)
	if ok1 {
		if unifiesAny(anyA, b) {
			return true
		}
	}

	anyB, ok2 := b.(types.Any)
	if ok2 {
		if unifiesAny(anyB, a) {
			return true
		}
	}

	if ok1 || ok2 {
		return false
	}

	switch a := a.(type) {
	case types.Null:
		_, ok := b.(types.Null)
		return ok
	case types.Boolean:
		_, ok := b.(types.Boolean)
		return ok
	case types.Number:
		_, ok := b.(types.Number)
		return ok
	case types.String:
		_, ok := b.(types.String)
		return ok
	case *types.Array:
		b, ok := b.(*types.Array)
		if !ok {
			return false
		}
		return unifiesArrays(a, b)
	case *types.Object:
		b, ok := b.(*types.Object)
		if !ok {
			return false
		}
		return unifiesObjects(a, b)
	case *types.Set:
		b, ok := b.(*types.Set)
		if !ok {
			return false
		}
		// A set type without an element type is the empty set, which is a
		// member of every set type.
		if a.Of() == nil || b.Of() == nil {
			return true
		}
		return unifies(types.Values(a), types.Values(b))
	case *types.Function:
		// NOTE(sr): variadic functions can only be internal ones, and we've forbidden
		// their replacement via `with`; so we disregard variadic here
		if types.Arity(a) == types.Arity(b) {
			aArgs := a.FuncArgs()
			bArgs := b.(*types.Function).FuncArgs()
			for i := range aArgs.Args {
				if !unifies(aArgs.Arg(i), bArgs.Arg(i)) {
					return false
				}
			}
			return true
		}
		return false
	default:
		panic("unreachable")
	}
}

func unifiesAny(a types.Any, b types.Type) bool {
	if _, ok := b.(*types.Function); ok {
		return false
	}
	for i := range a {
		if unifies(a[i], b) {
			return true
		}
	}
	return len(a) == 0
}

func unifiesArrays(a, b *types.Array) bool {

	if !unifiesArraysStatic(a, b) {
		return false
	}

	if !unifiesArraysStatic(b, a) {
		return false
	}

	return a.Dynamic() == nil || b.Dynamic() == nil || unifies(a.Dynamic(), b.Dynamic())
}

func unifiesArraysStatic(a, b *types.Array) bool {
	if a.Len() != 0 {
		for i := range a.Len() {
			if !unifies(a.Select(i), b.Select(i)) {
				return false
			}
		}
	}
	return true
}

func unifiesObjects(a, b *types.Object) bool {
	if !unifiesObjectsStatic(a, b) {
		return false
	}

	if !unifiesObjectsStatic(b, a) {
		return false
	}

	return a.DynamicValue() == nil || b.DynamicValue() == nil || unifies(a.DynamicValue(), b.DynamicValue())
}

func unifiesObjectsStatic(a, b *types.Object) bool {
	for _, k := range a.Keys() {
		tpeB := b.Select(k)
		if tpeB == nil {
			if a.DynamicValue() != nil || b.DynamicValue() != nil {
				continue
			}
			return false
		}
		if !unifies(a.Select(k), tpeB) {
			return false
		}
	}
	return true
}

// typeErrorCause defines an interface to determine the reason for a type
// error. The type error details implement this interface so that type checking
// can report more actionable errors.
type typeErrorCause interface {
	nilType() bool
}

func causedByNilType(err *Error) bool {
	cause, ok := err.Details.(typeErrorCause)
	if !ok {
		return false
	}
	return cause.nilType()
}

// ArgErrDetail represents a generic argument error.
type ArgErrDetail struct {
	Have []types.Type   `json:"have"`
	Want types.FuncArgs `json:"want"`
}

// Lines returns the string representation of the detail.
func (d *ArgErrDetail) Lines() []string {
	have := "have: " + formatArgs(d.Have)
	want := "want: " + d.Want.String()

	if !tooWideForTypeErr(have, want) {
		return []string{have, want}
	}

	// Positions that only exist on one side, as is the case for arity errors,
	// have nothing to be compared against, and are collapsed to their outermost
	// type constructor.
	haveArgs := util.Map(d.Have, elideType)
	wantArgs := util.Map(d.Want.Args, elideType)

	for i := range min(len(haveArgs), len(wantArgs)) {
		haveArgs[i], wantArgs[i] = diffArg(d.Have[i], d.Want.Args[i])
	}

	if d.Want.Variadic != nil {
		wantArgs = append(wantArgs, elideType(d.Want.Variadic)+"...")
	}

	return []string{
		"have: (" + strings.Join(haveArgs, ", ") + ")",
		"want: (" + strings.Join(wantArgs, ", ") + ")",
	}
}

// diffArg renders an actual and an expected argument type side by side. The two
// are only diffed if they are actually in conflict: an argument that the
// function would have accepted is not what the error is about, and expanding it
// is what makes these messages unreadable in the first place.
func diffArg(have, want types.Type) (string, string) {
	if have != nil && want != nil && unifies(unwrapNamedType(have), unwrapNamedType(want)) {
		return elideType(have), elideType(want)
	}
	return sprintDiff(have, want)
}

func (d *ArgErrDetail) nilType() bool {
	return slices.ContainsFunc(d.Have, types.Nil)
}

// UnificationErrDetail describes a type mismatch error when two values are
// unified (e.g., x = [1,2,y]).
type UnificationErrDetail struct {
	Left  types.Type `json:"a"`
	Right types.Type `json:"b"`
}

func (a *UnificationErrDetail) nilType() bool {
	return types.Nil(a.Left) || types.Nil(a.Right)
}

// Lines returns the string representation of the detail.
func (a *UnificationErrDetail) Lines() []string {
	leftLine := "left  : " + types.Sprint(a.Left)
	rightLine := "right : " + types.Sprint(a.Right)

	if tooWideForTypeErr(leftLine, rightLine) {
		left, right := sprintDiff(a.Left, a.Right)
		leftLine, rightLine = "left  : "+left, "right : "+right
	}

	if kind := sharedCompositeKind(a.Left, a.Right); kind != "" {
		return []string{leftLine, rightLine, "hint  : both sides are " + kind +
			" but their types differ, so they can never be equal (see " + matchErrorDocsURL + ")"}
	}

	return []string{leftLine, rightLine}
}

const matchErrorDocsURL = "https://www.openpolicyagent.org/docs/errors/rego-type-error/match-error"

// sharedCompositeKind returns the plural kind name when a and b are both
// objects, arrays, or sets. A mismatch between two values of the same kind is
// the one users most often read as "== cannot compare these", so it gets a hint.
func sharedCompositeKind(a, b types.Type) string {
	a, b = unwrapNamedType(a), unwrapNamedType(b)
	switch a.(type) {
	case *types.Object:
		if _, ok := b.(*types.Object); ok {
			return "objects"
		}
	case *types.Array:
		if _, ok := b.(*types.Array); ok {
			return "arrays"
		}
	case *types.Set:
		if _, ok := b.(*types.Set); ok {
			return "sets"
		}
	}
	return ""
}

// RefErrUnsupportedDetail describes an undefined reference error where the
// referenced value does not support dereferencing (e.g., scalars).
type RefErrUnsupportedDetail struct {
	Ref  Ref        `json:"ref"`  // invalid ref
	Pos  int        `json:"pos"`  // invalid element
	Have types.Type `json:"have"` // referenced type
}

// Lines returns the string representation of the detail.
func (r *RefErrUnsupportedDetail) Lines() []string {
	return []string{
		r.Ref.String(),
		strings.Repeat("^", len(r.Ref[:r.Pos+1].String())),
		fmt.Sprintf("have: %v", r.Have),
	}
}

// RefErrInvalidDetail describes an undefined reference error where the referenced
// value does not support the reference operand (e.g., missing object key,
// invalid key type, etc.)
type RefErrInvalidDetail struct {
	Ref   Ref        `json:"ref"`            // invalid ref
	Pos   int        `json:"pos"`            // invalid element
	Have  types.Type `json:"have,omitempty"` // type of invalid element (for var/ref elements)
	Want  types.Type `json:"want"`           // allowed type (for non-object values)
	OneOf []Value    `json:"oneOf"`          // allowed values (e.g., for object keys)
}

// Lines returns the string representation of the detail.
func (r *RefErrInvalidDetail) Lines() []string {
	lines := []string{r.Ref.String()}
	offset := len(r.Ref[:r.Pos].String()) + 1
	pad := strings.Repeat(" ", offset)
	lines = append(lines, pad+"^")
	if r.Have != nil {
		lines = append(lines, fmt.Sprintf("%shave (type): %v", pad, r.Have))
	} else {
		lines = append(lines, fmt.Sprintf("%shave: %v", pad, r.Ref[r.Pos]))
	}
	if len(r.OneOf) > 0 {
		lines = append(lines, fmt.Sprintf("%swant (one of): %v", pad, r.OneOf))
	} else if r.Want == nil {
		// Neither candidate keys nor a key type: the referenced value has no
		// selectable keys at all (e.g. an empty object).
		lines = append(lines, pad+"want (one of): []")
	} else {
		lines = append(lines, fmt.Sprintf("%swant (type): %v", pad, r.Want))
	}
	return lines
}

// RefErrIndexOutOfBoundsDetail describes an undefined reference error where an
// array with a known length is indexed outside of its bounds.
type RefErrIndexOutOfBoundsDetail struct {
	Ref    Ref `json:"ref"`    // invalid ref
	Pos    int `json:"pos"`    // invalid element
	Index  int `json:"index"`  // referenced index
	Length int `json:"length"` // length of the array
}

// Lines returns the string representation of the detail.
func (r *RefErrIndexOutOfBoundsDetail) Lines() []string {
	pad := strings.Repeat(" ", len(r.Ref[:r.Pos].String())+1)
	return []string{
		r.Ref.String(),
		pad + "^",
		fmt.Sprintf("%sindex %d out of bounds for array of length %d", pad, r.Index, r.Length),
	}
}

func formatArgs(args []types.Type) string {
	buf := make([]string, len(args))
	for i := range args {
		buf[i] = types.Sprint(args[i])
	}
	return "(" + strings.Join(buf, ", ") + ")"
}

func newRefErrInvalid(loc *Location, ref Ref, idx int, have, want types.Type, oneOf []Value) *Error {
	err := newRefError(loc, ref)
	err.Details = &RefErrInvalidDetail{
		Ref:   ref,
		Pos:   idx,
		Have:  have,
		Want:  want,
		OneOf: oneOf,
	}
	return err
}

func newRefErrIndexOutOfBounds(loc *Location, ref Ref, idx, index, length int) *Error {
	err := newRefError(loc, ref)
	err.Details = &RefErrIndexOutOfBoundsDetail{
		Ref:    ref,
		Pos:    idx,
		Index:  index,
		Length: length,
	}
	return err
}

func newRefErrUnsupported(loc *Location, ref Ref, idx int, have types.Type) *Error {
	var err *Error
	switch have.(type) {
	case *types.Function:
		var function string
		// drop any trailing references to unidentified parameters (e.g. __local1__)
		if match, err := regexp.MatchString(`__local[0-9]+__`, ref[len(ref)-1].Value.String()); err == nil && match {
			function = ref[:len(ref)-1].String()
		} else {
			function = ref.String()
		}

		err = NewError(TypeErr, loc, "function %s used as reference, not called", function)
	default:
		err = newRefError(loc, ref)
	}
	err.Details = &RefErrUnsupportedDetail{
		Ref:  ref,
		Pos:  idx,
		Have: have,
	}
	return err
}

func newRefError(loc *Location, ref Ref) *Error {
	return NewError(TypeErr, loc, "undefined ref: %v", ref)
}

func newArgError(loc *Location, builtinName Ref, msg string, have []types.Type, want types.FuncArgs) *Error {
	err := NewError(TypeErr, loc, "%v: %v", builtinName, msg)
	err.Details = &ArgErrDetail{
		Have: have,
		Want: want,
	}
	return err
}

// newCallError returns the error for a call to the function name when none of
// its definitions can succeed for the types of the arguments passed, with the
// errors found in them.
func newCallError(loc *Location, name Ref, errs Errors) *Error {
	err := NewError(TypeErr, loc, "%v: invalid argument(s)", name)
	err.Details = &callErrDetail{Errors: errs}
	return err
}

type callErrDetail struct {
	Errors Errors `json:"errors"`
}

// Lines returns the errors found in the function bodies, indenting their
// details beneath them.
func (d *callErrDetail) Lines() []string {
	var lines []string
	for _, err := range d.Errors {
		line := err.Message
		if prefix := errorPrefix(err.Location); prefix != "" {
			line = prefix + ": " + line
		}
		lines = append(lines, line)
		if err.Details != nil {
			for _, l := range err.Details.Lines() {
				lines = append(lines, "\t"+l)
			}
		}
	}
	return lines
}

func getOneOfForNode(node *typeTreeNode) []Value {
	return util.SortedFunc(node.Children().Keys(), Value.Compare)
}

func getOneOfForType(tpe types.Type) (result []Value) {
	switch tpe := tpe.(type) {
	case *types.Object:
		result = util.Map(tpe.Keys(), MustInterfaceToValue)
	case *types.Recursive:
		return getOneOfForType(tpe.Unwrap())
	case types.Any:
		result = slices.Grow(result, len(tpe))
		for _, object := range tpe {
			objRes := getOneOfForType(object)
			result = append(result, objRes...)
		}
	}

	return util.SortedFunc(removeDuplicate(result), Value.Compare)
}

func removeDuplicate(list []Value) []Value {
	seen := make(map[Value]bool)
	var newResult []Value
	for _, item := range list {
		if !seen[item] {
			newResult = append(newResult, item)
			seen[item] = true
		}
	}
	return newResult
}

func getArgTypes(env *TypeEnv, args []*Term) (pre []types.Type) {
	pre = make([]types.Type, len(args))
	for i := range args {
		pre[i] = env.GetByValue(args[i].Value)
	}
	return pre
}

// putSchemaType puts tpe, the type of a schema, at ref in the tree of env, which
// wraps the environment a rule is checked in. If ref is within the type of a
// document, that type is overridden at ref.
//
// The nodes of the enclosing tree along ref are copied into env's, so that
// documents next to ref keep their types without them having to be computed:
// for data, that would be the types of all rules.
func putSchemaType(env *TypeEnv, ref Ref, tpe types.Type, rule *Rule) *Error {
	root := env.tree.Child(ref[0].Value)
	for e := env.next; root == nil && e != nil; e = e.next {
		root = e.tree.Child(ref[0].Value)
	}

	if root == nil {
		if len(ref) > 1 && RootDocumentNames.Contains(ref[0]) {
			// Nothing else is known about the root document.
			obj, err := getObjectType(ref[1:], tpe, rule, dynamicAnyAny)
			if err != nil {
				return err
			}
			env.tree.Put(ref[:1], obj)
			return nil
		}
		env.tree.Put(ref, tpe)
		return nil
	}

	// As override would, reject keys that cannot be in an object type, like vars.
	if _, err := getKeys(ref[1:], rule); err != nil {
		return err
	}

	parent, node := env.tree, root
	for i := range ref {
		switch {
		case i == len(ref)-1:
			parent.putChild(&typeTreeNode{key: ref[i].Value, value: tpe})
			return nil
		case node == nil:
			parent.Put(ref[i:], tpe)
			return nil
		case node.Leaf():
			newType, err := override(ref[i+1:], node.Value(), tpe, rule)
			if err != nil {
				return err
			}
			parent.putChild(&typeTreeNode{key: ref[i].Value, value: newType})
			return nil
		}

		cpy := &typeTreeNode{key: node.key}
		node.Children().Iter(func(_ Value, child *typeTreeNode) bool {
			cpy.putChild(child)
			return false
		})
		parent.putChild(cpy)
		parent, node = cpy, node.Child(ref[i+1].Value)
	}

	return nil
}

var dynamicAnyAny = types.NewDynamicProperty(types.A, types.A)

// override takes a type t and returns a type obtained from t where the path represented by ref within it has type o (overriding the original type of that path)
func override(ref Ref, t types.Type, o types.Type, rule *Rule) (types.Type, *Error) {
	var newStaticProps []*types.StaticProperty
	if r, ok := t.(*types.Recursive); ok {
		t = r.Unwrap()
	}
	obj, ok := t.(*types.Object)
	if !ok {
		return getObjectType(ref, o, rule, dynamicAnyAny)
	}
	found := false
	if ok {
		for _, prop := range obj.StaticProperties() {
			valueCopy := prop.Value
			key, err := InterfaceToValue(prop.Key)
			if err != nil {
				return nil, NewError(TypeErr, rule.Location, "unexpected error in override: %s", err.Error())
			}
			if len(ref) > 0 && ref[0].Value.Compare(key) == 0 {
				found = true
				if len(ref) == 1 {
					valueCopy = o
				} else {
					newVal, err := override(ref[1:], valueCopy, o, rule)
					if err != nil {
						return nil, err
					}
					valueCopy = newVal
				}
			}
			newStaticProps = append(newStaticProps, types.NewStaticProperty(prop.Key, valueCopy))
		}
	}

	// ref[0] is not a top-level key in staticProps, so it must be added
	if !found {
		newType, err := getObjectType(ref, o, rule, obj.DynamicProperties())
		if err != nil {
			return nil, err
		}
		newStaticProps = append(newStaticProps, newType.StaticProperties()...)
	}
	return types.NewObject(newStaticProps, obj.DynamicProperties()), nil
}

func getKeys(ref Ref, rule *Rule) ([]any, *Error) {
	keys := make([]any, 0, len(ref))
	for _, refElem := range ref {
		key, err := JSON(refElem.Value)
		if err != nil {
			return nil, NewError(TypeErr, rule.Location, "error getting key from value: %s", err.Error())
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func getObjectTypeRec(keys []any, o types.Type, d *types.DynamicProperty) *types.Object {
	if len(keys) == 1 {
		return types.NewObject([]*types.StaticProperty{types.NewStaticProperty(keys[0], o)}, d)
	}

	staticProps := []*types.StaticProperty{types.NewStaticProperty(keys[0], getObjectTypeRec(keys[1:], o, d))}
	return types.NewObject(staticProps, d)
}

func getObjectType(ref Ref, o types.Type, rule *Rule, d *types.DynamicProperty) (*types.Object, *Error) {
	keys, err := getKeys(ref, rule)
	if err != nil {
		return nil, err
	}
	return getObjectTypeRec(keys, o, d), nil
}

func getRuleAnnotation(as *AnnotationSet, rule *Rule) (result []*SchemaAnnotation) {
	for _, x := range as.GetSubpackagesScope(rule.Module.Package.Path) {
		result = append(result, x.Schemas...)
	}

	if x := as.GetPackageScope(rule.Module.Package); x != nil {
		result = append(result, x.Schemas...)
	}

	if x := as.GetDocumentScope(rule.Ref().GroundPrefix()); x != nil {
		result = append(result, x.Schemas...)
	}

	for _, x := range as.GetRuleScope(rule) {
		result = append(result, x.Schemas...)
	}

	return result
}

func processAnnotation(ss *SchemaSet, annot *SchemaAnnotation, rule *Rule, allowNet []string) (types.Type, *Error) {
	var schema any
	if annot.Schema != nil {
		if ss == nil {
			return nil, nil
		}
		if schema = ss.Get(annot.Schema); schema == nil {
			return nil, NewError(TypeErr, rule.Location, "undefined schema: %v", annot.Schema)
		}
	} else if annot.Definition != nil {
		schema = *annot.Definition
	}

	tpe, err := loadSchema(schema, allowNet)
	if err != nil {
		return nil, NewError(TypeErr, rule.Location, "%s", err.Error())
	}

	return tpe, nil
}

func errAnnotationRedeclared(a *Annotations, other *Location) *Error {
	return NewError(TypeErr, a.Location, "%v annotation redeclared: %v", a.Scope, other)
}
