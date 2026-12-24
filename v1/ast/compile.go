// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/open-policy-agent/opa/internal/debug"
	"github.com/open-policy-agent/opa/internal/gojsonschema"
	"github.com/open-policy-agent/opa/v1/ast/internal/keyword"
	"github.com/open-policy-agent/opa/v1/ast/location"
	"github.com/open-policy-agent/opa/v1/metrics"
	"github.com/open-policy-agent/opa/v1/types"
	"github.com/open-policy-agent/opa/v1/util"
)

const (
	// CompileErrorLimitDefault is the default number
	// of errors a compiler will allow before exiting.
	CompileErrorLimitDefault = 10
	LocalVarPrefix           = "__local"

	errAssignInNegated    = "cannot assign vars inside negated expression"
	errAssignInAndOperand = "cannot assign vars inside implicit and operand"
	errAssignInOrOperand  = "cannot assign vars inside implicit or operand"
)

var (
	// SafetyCheckVisitorParams defines the AST visitor parameters to use for collecting
	// variables during the safety check. This has to be exported because it's relied on
	// by the copy propagation implementation in topdown.
	SafetyCheckVisitorParams = VarVisitorParams{SkipRefCallHead: true, SkipClosures: true}
	// TODO(tsandall): Improve this so that users can either supply this list explicitly
	// or the information is maintained on the built-in function declaration. What we really
	// need to know is whether the built-in function allows callers to push down output
	// values or not. It's unlikely that anything outside of OPA does this today so this
	// solution is fine for now.
	comprehensionIndexDenylist = map[string]int{WalkBuiltin.Name: len(WalkBuiltin.Decl.FuncArgs().Args)}
	errLimitReached            = newErrorString(CompileErr, nil, "error limit reached")
	emptyPackage               = &Package{Path: Ref{VarTerm("")}}
	futureKeywordsPrefix       = Ref{FutureRootDocument, InternedTerm("keywords")}
)

// Compiler contains the state of a compilation process.
type Compiler struct {

	// Errors contains errors that occurred during the compilation process.
	// If there are one or more errors, the compilation process is considered
	// "failed".
	Errors Errors

	// Modules contains the compiled modules. The compiled modules are the
	// output of the compilation process. If the compilation process failed,
	// there is no guarantee about the state of the modules.
	Modules map[string]*Module

	// ModuleTree organizes the modules into a tree where each node is keyed by
	// an element in the module's package path. E.g., given modules containing
	// the following package directives: "a", "a.b", "a.c", and "a.b", the
	// resulting module tree would be:
	//
	//  root
	//    |
	//    +--- data (no modules)
	//           |
	//           +--- a (1 module)
	//                |
	//                +--- b (2 modules)
	//                |
	//                +--- c (1 module)
	//
	ModuleTree *ModuleTreeNode

	// RuleTree organizes rules into a tree where each node is keyed by an
	// element in the rule's path. The rule path is the concatenation of the
	// containing package and the stringified rule name. E.g., given the
	// following module:
	//
	//  package ex
	//  p[1] { true }
	//  p[2] { true }
	//  q = true
	//  a.b.c = 3
	//
	//  root
	//    |
	//    +--- data (no rules)
	//           |
	//           +--- ex (no rules)
	//                |
	//                +--- p (2 rules)
	//                |
	//                +--- q (1 rule)
	//                |
	//                +--- a
	//                     |
	//                     +--- b
	//                          |
	//                          +--- c (1 rule)
	//
	// Another example with general refs containing vars at arbitrary locations:
	//
	//  package ex
	//  a.b[x].d { x := "c" }            # R1
	//  a.b.c[x] { x := "d" }            # R2
	//  a.b[x][y] { x := "c"; y := "d" } # R3
	//  p := true                        # R4
	//
	//  root
	//    |
	//    +--- data (no rules)
	//           |
	//           +--- ex (no rules)
	//                |
	//                +--- a
	//                |    |
	//                |    +--- b (R1, R3)
	//                |         |
	//                |         +--- c (R2)
	//                |
	//                +--- p (R4)
	RuleTree *TreeNode

	// Graph contains dependencies between rules. An edge (u,v) is added to the
	// graph if rule 'u' refers to the virtual document defined by 'v'.
	Graph *Graph

	// TypeEnv holds type information for values inferred by the compiler.
	TypeEnv *TypeEnv

	// RewrittenVars is a mapping of variables that have been rewritten
	// with the key being the generated name and value being the original.
	RewrittenVars map[Var]Var

	// Capabilities required by the modules that were compiled.
	Required *Capabilities

	localvargen                *localVarGenerator
	moduleLoader               ModuleLoader
	externalSources            *util.HasherMap[Ref, ExternalRuleSource]
	lazySets                   []*LazyRuleSet         // see WithLazyRuleSet
	lazyRules                  map[*Rule]*LazyRuleSet // lazy rule sets by their placeholders in RuleTree
	stages                     []stage
	maxErrs                    int
	errCount                   uint32
	mu                         *sync.Mutex // Mutex to protect both 'errCount' and 'Errors'
	sorted                     []string    // list of sorted module names
	pathExists                 func([]string) (bool, error)
	pathConflictCheckRoots     []string
	injectedVirtual            func(Ref) bool // optional custom virtual document checker
	after                      map[string][]CompilerStageDefinition
	metrics                    metrics.Metrics
	capabilities               *Capabilities                 // user-supplied capabilities
	defaultBuiltins            *defaultBuiltins              // built-in function state to start from, see ExternalIndex.Tree
	imports                    map[string][]*Import          // saved imports from stripping
	builtins                   map[string]*Builtin           // universe of built-in functions
	customBuiltins             map[string]*Builtin           // user-supplied custom built-in functions (deprecated: use capabilities)
	unsafeBuiltinsMap          map[string]struct{}           // user-supplied set of unsafe built-ins functions to block (deprecated: use capabilities)
	deprecatedBuiltinsMap      map[string]struct{}           // set of deprecated, but not removed, built-in functions
	enablePrintStatements      bool                          // indicates if print statements should be elided (default)
	comprehensionIndices       map[*Term]*ComprehensionIndex // comprehension key index
	initialized                bool                          // indicates if init() has been called
	debug                      debug.Debug                   // emits debug information produced during compilation
	schemaSet                  *SchemaSet                    // user-supplied schemas for input and data documents
	inputType                  types.Type                    // global input type retrieved from schema set
	annotationSet              *AnnotationSet                // hierarchical set of annotations
	strict                     bool                          // enforce strict compilation checks
	keepModules                bool                          // whether to keep the unprocessed, parse modules (below)
	parsedModules              map[string]*Module            // parsed, but otherwise unprocessed modules, kept track of when keepModules is true
	compileInPlace             bool                          // whether Compile may mutate the modules it is given, instead of copying them
	useTypeCheckAnnotations    bool                          // whether to provide annotated information (schemas) to the type checker
	allowUndefinedFuncCalls    bool                          // don't error on calls to unknown functions.
	externalFuncs              func(Ref) bool                // refs of functions defined outside the modules compiled, see WithExternalFunctionCalls
	externalArity              map[string]int                // arity of the external functions called, from the calls
	evalMode                   CompilerEvalMode              //
	rewriteTestRulesForTracing bool                          // rewrite test rules to capture dynamic values for tracing.
	defaultRegoVersion         RegoVersion
	skipStages                 map[StageID]struct{} // stages to skip during compilation
	plan                       *executionPlan       // computed execution plan (cached)
	unusedImports              []*Import            // imports found unused during ref resolution, reported by CheckUnusedImports
	unrecoverableErr           bool                 // at least one recorded error prevents the remaining stages from running
}

func (c *Compiler) DefaultRegoVersion() RegoVersion {
	return c.defaultRegoVersion
}

// CompilerStage defines the interface for stages in the compiler.
type CompilerStage func(*Compiler) *Error

// StageID uniquely identifies a compiler stage.
type StageID string

// Compiler stage identifiers.
// Please use them when you depend on a compiler stage, like via  [ast.Compiler.WithStageAfterID].
// There is no guarantee that they are stable across OPA versions, but using the identifiers
// at least lets you know what your attention is needed when you depend on the stages.
const (
	StageResolveRefs                StageID = "ResolveRefs"
	StageCheckUnusedImports         StageID = "CheckUnusedImports"
	StageInitLocalVarGen            StageID = "InitLocalVarGen"
	StageRewriteRuleHeadRefs        StageID = "RewriteRuleHeadRefs"
	StageCheckKeywordOverrides      StageID = "CheckKeywordOverrides"
	StageCheckDuplicateImports      StageID = "CheckDuplicateImports"
	StageRemoveImports              StageID = "RemoveImports"
	StageSetModuleTree              StageID = "SetModuleTree"
	StageSetRuleTree                StageID = "SetRuleTree"
	StageRewriteLocalVars           StageID = "RewriteLocalVars"
	StageRewriteTemplateStrings     StageID = "RewriteTemplateStrings"
	StageCheckVoidCalls             StageID = "CheckVoidCalls"
	StageRewritePrintCalls          StageID = "RewritePrintCalls"
	StageRewriteExprTerms           StageID = "RewriteExprTerms"
	StageParseMetadataBlocks        StageID = "ParseMetadataBlocks"
	StageSetAnnotationSet           StageID = "SetAnnotationSet"
	StageRewriteRegoMetadataCalls   StageID = "RewriteRegoMetadataCalls"
	StageSetGraph                   StageID = "SetGraph"
	StageRewriteComprehensionTerms  StageID = "RewriteComprehensionTerms"
	StageRewriteRefsInHead          StageID = "RewriteRefsInHead"
	StageRewriteWithValues          StageID = "RewriteWithValues"
	StageCheckRuleConflicts         StageID = "CheckRuleConflicts"
	StageCheckUndefinedFuncs        StageID = "CheckUndefinedFuncs"
	StageCheckSafetyRuleHeads       StageID = "CheckSafetyRuleHeads"
	StageCheckSafetyRuleBodies      StageID = "CheckSafetyRuleBodies"
	StageRewriteEquals              StageID = "RewriteEquals"
	StageRewriteLogicalAnd          StageID = "RewriteLogicalAnd"
	StageRewriteDynamicTerms        StageID = "RewriteDynamicTerms"
	StageRewriteTestRulesForTracing StageID = "RewriteTestRulesForTracing"
	StageCheckRecursion             StageID = "CheckRecursion"
	StageCheckTypes                 StageID = "CheckTypes"
	StageCheckUnsafeBuiltins        StageID = "CheckUnsafeBuiltins"
	StageCheckDeprecatedBuiltins    StageID = "CheckDeprecatedBuiltins"
	StageBuildRuleIndices           StageID = "BuildRuleIndices"
	StageBuildComprehensionIndices  StageID = "BuildComprehensionIndices"
	StageBuildRequiredCapabilities  StageID = "BuildRequiredCapabilities"

	// These only exist in the [ast.QueryCompiler]:
	StageCheckSafety StageID = "CheckSafety"
)

// AllStages returns the complete list of compiler stages in execution order.
func AllStages() []StageID {
	return []StageID{
		StageResolveRefs,
		StageCheckUnusedImports,
		StageInitLocalVarGen,
		StageRewriteRuleHeadRefs,
		StageCheckKeywordOverrides,
		StageCheckDuplicateImports,
		StageRemoveImports,
		StageSetModuleTree,
		StageSetRuleTree,
		StageRewriteLocalVars,
		StageRewriteTemplateStrings,
		StageCheckVoidCalls,
		StageRewritePrintCalls,
		StageRewriteExprTerms,
		StageParseMetadataBlocks,
		StageSetAnnotationSet,
		StageRewriteRegoMetadataCalls,
		StageSetGraph,
		StageRewriteComprehensionTerms,
		StageRewriteRefsInHead,
		StageRewriteWithValues,
		StageCheckRuleConflicts,
		StageCheckUndefinedFuncs,
		StageCheckSafetyRuleHeads,
		StageCheckSafetyRuleBodies,
		StageRewriteEquals,
		StageRewriteLogicalAnd,
		StageRewriteDynamicTerms,
		StageRewriteTestRulesForTracing,
		StageCheckRecursion,
		StageCheckTypes,
		StageCheckUnsafeBuiltins,
		StageCheckDeprecatedBuiltins,
		StageBuildRuleIndices,
		StageBuildComprehensionIndices,
		StageBuildRequiredCapabilities,
	}
}

// CompilerEvalMode allows toggling certain stages that are only
// needed for certain modes, Concretely, only "topdown" mode will
// have the compiler build comprehension and rule indices.
type CompilerEvalMode uint8

const (
	// EvalModeTopdown (default) instructs the compiler to build rule
	// and comprehension indices used by topdown evaluation.
	EvalModeTopdown CompilerEvalMode = iota

	// EvalModeIR makes the compiler skip the stages for comprehension
	// and rule indices.
	EvalModeIR
)

// CompilerStageDefinition defines a compiler stage
type CompilerStageDefinition struct {
	Name       string
	MetricName string
	Stage      CompilerStage
}

// executionPlan represents the complete ordered list of stages to execute.
type executionPlan struct {
	stages []plannedStage
}

// plannedStage represents a single stage in the execution plan.
type plannedStage struct {
	name       string
	metricName string
	f          func()
}

// RulesOptions defines the options for retrieving rules by Ref from the
// compiler.
type RulesOptions struct {
	// IncludeHiddenModules determines if the result contains hidden modules,
	// currently only the "system" namespace, i.e. "data.system.*".
	IncludeHiddenModules bool
}

// QueryContext contains contextual information for running an ad-hoc query.
//
// Ad-hoc queries can be run in the context of a package and imports may be
// included to provide concise access to data.
type QueryContext struct {
	Package *Package
	Imports []*Import
}

// NewQueryContext returns a new QueryContext object.
func NewQueryContext() *QueryContext {
	return &QueryContext{}
}

// WithPackage sets the pkg on qc.
func (qc *QueryContext) WithPackage(pkg *Package) *QueryContext {
	if qc == nil {
		qc = NewQueryContext()
	}
	qc.Package = pkg
	return qc
}

// WithImports sets the imports on qc.
func (qc *QueryContext) WithImports(imports []*Import) *QueryContext {
	if qc == nil {
		qc = NewQueryContext()
	}
	qc.Imports = imports
	return qc
}

// Copy returns a deep copy of qc.
func (qc *QueryContext) Copy() *QueryContext {
	if qc == nil {
		return nil
	}
	cpy := *qc
	if cpy.Package != nil {
		cpy.Package = qc.Package.Copy()
	}
	cpy.Imports = util.Map(qc.Imports, (*Import).Copy)
	return &cpy
}

// QueryCompiler defines the interface for compiling ad-hoc queries.
type QueryCompiler interface {

	// Compile should be called to compile ad-hoc queries. The return value is
	// the compiled version of the query.
	Compile(q Body) (Body, error)

	// TypeEnv returns the type environment built after running type checking
	// on the query.
	TypeEnv() *TypeEnv

	// WithContext sets the QueryContext on the QueryCompiler. Subsequent calls
	// to Compile will take the QueryContext into account.
	WithContext(qctx *QueryContext) QueryCompiler

	// WithEnablePrintStatements enables print statements in queries compiled
	// with the QueryCompiler.
	WithEnablePrintStatements(yes bool) QueryCompiler

	// WithUnsafeBuiltins sets the built-in functions to treat as unsafe and not
	// allow inside of queries. By default the query compiler inherits the
	// compiler's unsafe built-in functions. This function allows callers to
	// override that set. If an empty (non-nil) map is provided, all built-ins
	// are allowed.
	WithUnsafeBuiltins(unsafe map[string]struct{}) QueryCompiler

	// WithStageAfter registers a stage to run during query compilation after
	// the named stage.
	//
	// Caution: Use [QueryCompiler.WithStageAfterID] instead. It provides
	// more (Golang) compile-time safety
	WithStageAfter(after string, stage QueryCompilerStageDefinition) QueryCompiler

	// WithStageAfterID registers a stage to run during query compilation after
	// the named stage.
	WithStageAfterID(after StageID, stage QueryCompilerStageDefinition) QueryCompiler

	// RewrittenVars maps generated vars in the compiled query to vars from the
	// parsed query. For example, given the query "input := 1" the rewritten
	// query would be "__local0__ = 1". The mapping would then be {__local0__: input}.
	RewrittenVars() map[Var]Var

	// ComprehensionIndex returns an index data structure for the given comprehension
	// term. If no index is found, returns nil.
	ComprehensionIndex(term *Term) *ComprehensionIndex

	// WithStrict enables strict mode for the query compiler.
	WithStrict(strict bool) QueryCompiler
}

// QueryCompilerStage defines the interface for stages in the query compiler.
type QueryCompilerStage func(QueryCompiler, Body) (Body, error)

// QueryCompilerStageDefinition defines a QueryCompiler stage
type QueryCompilerStageDefinition struct {
	Name       string
	MetricName string
	Stage      QueryCompilerStage
}

type stage struct {
	name       StageID
	metricName string
	f          func()
}

// NewCompiler returns a new empty compiler.
func NewCompiler() *Compiler {

	c := &Compiler{
		Modules:               map[string]*Module{},
		RewrittenVars:         map[Var]Var{},
		Required:              &Capabilities{},
		externalSources:       util.NewHasherMap[Ref, ExternalRuleSource](RefEqual),
		maxErrs:               CompileErrorLimitDefault,
		mu:                    &sync.Mutex{},
		after:                 map[string][]CompilerStageDefinition{},
		unsafeBuiltinsMap:     map[string]struct{}{},
		deprecatedBuiltinsMap: map[string]struct{}{},
		comprehensionIndices:  map[*Term]*ComprehensionIndex{},
		debug:                 debug.Discard(),
		defaultRegoVersion:    DefaultRegoVersion,
	}

	c.ModuleTree = NewModuleTree(nil)
	c.RuleTree = NewRuleTree(c.ModuleTree)

	c.stages = []stage{
		// Reference resolution should run first as it may be used to lazily
		// load additional modules. If any stages run before resolution, they
		// need to be re-run after resolution.
		{StageResolveRefs, "compile_stage_resolve_refs", c.resolveAllRefs},
		{StageCheckUnusedImports, "compile_stage_check_unused_imports", c.checkUnusedImports},
		// The local variable generator must be initialized after references are
		// resolved and the dynamic module loader has run but before subsequent
		// stages that need to generate variables.
		{StageInitLocalVarGen, "compile_stage_init_local_var_gen", c.initLocalVarGen},
		{StageRewriteRuleHeadRefs, "compile_stage_rewrite_rule_head_refs", c.rewriteRuleHeadRefs},
		{StageCheckKeywordOverrides, "compile_stage_check_keyword_overrides", c.checkKeywordOverrides},
		{StageCheckDuplicateImports, "compile_stage_check_imports", c.checkImports},
		{StageRemoveImports, "compile_stage_remove_imports", c.removeImports},
		{StageSetModuleTree, "compile_stage_set_module_tree", c.setModuleTree},
		{StageSetRuleTree, "compile_stage_set_rule_tree", c.setRuleTree}, // depends on RewriteRuleHeadRefs
		{StageRewriteLocalVars, "compile_stage_rewrite_local_vars", c.rewriteLocalVars},
		{StageRewriteTemplateStrings, "compile_stage_rewrite_template_strings", c.rewriteTemplateStrings},
		{StageCheckVoidCalls, "compile_stage_check_void_calls", c.checkVoidCalls},
		{StageRewritePrintCalls, "compile_stage_rewrite_print_calls", c.rewritePrintCalls},
		{StageRewriteExprTerms, "compile_stage_rewrite_expr_terms", c.rewriteExprTerms},
		{StageParseMetadataBlocks, "compile_stage_parse_metadata_blocks", c.parseMetadataBlocks},
		{StageSetAnnotationSet, "compile_stage_set_annotationset", c.setAnnotationSet},
		{StageRewriteRegoMetadataCalls, "compile_stage_rewrite_rego_metadata_calls", c.rewriteRegoMetadataCalls},
		{StageSetGraph, "compile_stage_set_graph", c.setGraph},
		{StageRewriteComprehensionTerms, "compile_stage_rewrite_comprehension_terms", c.rewriteComprehensionTerms},
		{StageRewriteRefsInHead, "compile_stage_rewrite_refs_in_head", c.rewriteRefsInHead},
		{StageRewriteWithValues, "compile_stage_rewrite_with_values", c.rewriteWithModifiers},
		{StageCheckRuleConflicts, "compile_stage_check_rule_conflicts", c.checkRuleConflicts},
		{StageCheckUndefinedFuncs, "compile_stage_check_undefined_funcs", c.checkUndefinedFuncs},
		{StageCheckSafetyRuleHeads, "compile_stage_check_safety_rule_heads", c.checkSafetyRuleHeads},
		{StageCheckSafetyRuleBodies, "compile_stage_check_safety_rule_bodies", c.checkSafetyRuleBodies},
		{StageRewriteEquals, "compile_stage_rewrite_equals", c.rewriteEquals},
		{StageRewriteLogicalAnd, "compile_stage_rewrite_logical_and", c.rewriteLogicalAnd},
		{StageRewriteDynamicTerms, "compile_stage_rewrite_dynamic_terms", c.rewriteDynamicTerms},                       // stages before CheckTypes must not rewrite hoisted terms, see recordSubjectNoCopy
		{StageRewriteTestRulesForTracing, "compile_stage_rewrite_test_rules_for_tracing", c.rewriteTestRuleEqualities}, // must run after RewriteDynamicTerms
		{StageCheckRecursion, "compile_stage_check_recursion", c.checkRecursion},
		{StageCheckTypes, "compile_stage_check_types", c.checkTypes}, // must be run after CheckRecursion
		{StageCheckUnsafeBuiltins, "compile_state_check_unsafe_builtins", c.checkUnsafeBuiltins},
		{StageCheckDeprecatedBuiltins, "compile_state_check_deprecated_builtins", c.checkDeprecatedBuiltins},
		{StageBuildRuleIndices, "compile_stage_rebuild_indices", c.buildRuleIndices},
		{StageBuildComprehensionIndices, "compile_stage_rebuild_comprehension_indices", c.buildComprehensionIndices},
		{StageBuildRequiredCapabilities, "compile_stage_build_required_capabilities", c.buildRequiredCapabilities},
	}

	return c
}

// SetErrorLimit sets the number of errors the compiler can encounter before it
// quits. Zero or a negative number indicates no limit.
func (c *Compiler) SetErrorLimit(limit int) *Compiler {
	c.maxErrs = limit
	return c
}

// WithEnablePrintStatements enables print statements inside of modules compiled
// by the compiler. If print statements are not enabled, calls to print() are
// erased at compile-time.
func (c *Compiler) WithEnablePrintStatements(yes bool) *Compiler {
	c.enablePrintStatements = yes
	return c
}

// WithPathConflictsCheck enables base-virtual document conflict
// detection. The compiler will check that rules don't overlap with
// paths that exist as determined by the provided callable.
func (c *Compiler) WithPathConflictsCheck(fn func([]string) (bool, error)) *Compiler {
	c.pathExists = fn
	return c
}

// WithPathConflictsCheckRoots enables checking path conflicts from the specified root instead
// of the top root node. Limiting conflict checks to a known set of roots, such as bundle roots,
// improves performance. Each root has the format of a "/"-delimited string, excluding the "data"
// root document.
func (c *Compiler) WithPathConflictsCheckRoots(rootPaths []string) *Compiler {
	c.pathConflictCheckRoots = rootPaths
	return c
}

// WithStageAfter registers a stage to run during compilation after
// the named stage.
//
// Caution: Consider using [Compiler.WithStageAfterID] instead. It provides
// more (Golang) compile-time safety
func (c *Compiler) WithStageAfter(after string, stage CompilerStageDefinition) *Compiler {
	c.after[after] = append(c.after[after], stage)
	c.plan = nil // invalidate cached plan
	return c
}

// WithStageAfterID registers a stage to run during compilation after
// the identified stage.
func (c *Compiler) WithStageAfterID(after StageID, stage CompilerStageDefinition) *Compiler {
	return c.WithStageAfter(string(after), stage)
}

// WithSkipStages configures the compiler to skip the specified stages during
// compilation. This invalidates any cached execution plan.
func (c *Compiler) WithSkipStages(stages ...StageID) *Compiler {
	if c.skipStages == nil {
		c.skipStages = make(map[StageID]struct{}, len(stages))
	}
	for _, s := range stages {
		c.skipStages[s] = struct{}{}
	}
	c.plan = nil // invalidate cached plan
	return c
}

// WithOnlyStagesUpTo configures the compiler to run only stages up to and
// including the specified target stage. All stages after the target will be skipped.
func (c *Compiler) WithOnlyStagesUpTo(target StageID) *Compiler {
	allStages := AllStages()
	i := slices.Index(allStages, target)
	if i == -1 {
		return c
	}
	return c.WithSkipStages(allStages[i+1:]...)
}

// WithMetrics will set a metrics.Metrics and be used for profiling
// the Compiler instance.
func (c *Compiler) WithMetrics(metrics metrics.Metrics) *Compiler {
	c.metrics = metrics
	return c
}

// WithCapabilities sets capabilities to enable during compilation. Capabilities allow the caller
// to specify the set of built-in functions available to the policy. In the future, capabilities
// may be able to restrict access to other language features. Capabilities allow callers to check
// if policies are compatible with a particular version of OPA. If policies are a compiled for a
// specific version of OPA, there is no guarantee that _this_ version of OPA can evaluate them
// successfully.
func (c *Compiler) WithCapabilities(capabilities *Capabilities) *Compiler {
	c.capabilities = capabilities
	return c
}

// Capabilities returns the capabilities enabled during compilation.
func (c *Compiler) Capabilities() *Capabilities {
	return c.capabilities
}

// WithDebug sets where debug messages are written to. Passing `nil` has no
// effect.
func (c *Compiler) WithDebug(sink io.Writer) *Compiler {
	if sink != nil {
		c.debug = debug.New(sink)
	}
	return c
}

// WithBuiltins is deprecated.
//
// Deprecated: Use WithCapabilities instead.
func (c *Compiler) WithBuiltins(builtins map[string]*Builtin) *Compiler {
	c.customBuiltins = maps.Clone(builtins)
	return c
}

// WithUnsafeBuiltins is deprecated.
//
// Deprecated: Use WithCapabilities instead.
func (c *Compiler) WithUnsafeBuiltins(unsafeBuiltins map[string]struct{}) *Compiler {
	maps.Copy(c.unsafeBuiltinsMap, unsafeBuiltins)
	return c
}

// WithStrict toggles strict mode in the compiler.
func (c *Compiler) WithStrict(strict bool) *Compiler {
	c.strict = strict
	return c
}

// WithKeepModules enables retaining unprocessed modules in the compiler.
// Note that the modules aren't copied on the way in or out -- so when
// accessing them via ParsedModules(), mutations will occur in the module
// map that was passed into Compile().`
func (c *Compiler) WithKeepModules(y bool) *Compiler {
	c.keepModules = y
	return c
}

// WithCompileInPlace lets Compile mutate the modules it is given, instead of
// copying them: the caller must not use them afterwards. Since the unprocessed
// modules cannot be retained, combining this with WithKeepModules fails
// compilation. For callers that parse only to compile, this halves what
// compiling holds.
func (c *Compiler) WithCompileInPlace(y bool) *Compiler {
	c.compileInPlace = y
	return c
}

// WithUseTypeCheckAnnotations use schema annotations during type checking
func (c *Compiler) WithUseTypeCheckAnnotations(enabled bool) *Compiler {
	c.useTypeCheckAnnotations = enabled
	return c
}

func (c *Compiler) WithAllowUndefinedFunctionCalls(allow bool) *Compiler {
	c.allowUndefinedFuncCalls = allow
	return c
}

// WithExternalFunctionCalls lets rules call functions defined outside the
// modules compiled, like another bundle's, which OPA compiles along with them
// when it activates both. A call to a ground data reference for which external
// returns true, and that no module compiled defines, compiles with
// the function's arity taken from the calls: exactly from one whose result is
// bound to a variable, and as the number of its operands from one written as a
// statement. Safety is checked as usual; other undefined functions are errors.
// Experimental.
func (c *Compiler) WithExternalFunctionCalls(external func(Ref) bool) *Compiler {
	c.externalFuncs = external
	return c
}

func (c *Compiler) isExternalCall(ref Ref) bool {
	return c.externalFuncs != nil && ref.IsGround() && ref.HasPrefix(DefaultRootRef) &&
		c.builtins[ref.String()] == nil && len(c.GetRulesExact(ref)) == 0 && c.externalFuncs(ref)
}

// WithEvalMode allows setting the CompilerEvalMode of the compiler
func (c *Compiler) WithEvalMode(e CompilerEvalMode) *Compiler {
	c.evalMode = e
	return c
}

// WithRewriteTestRules enables rewriting test rules to capture dynamic values in local variables,
// so they can be accessed by tracing.
func (c *Compiler) WithRewriteTestRules(rewrite bool) *Compiler {
	c.rewriteTestRulesForTracing = rewrite
	return c
}

// ParsedModules returns the parsed, unprocessed modules from the compiler.
// It is `nil` if keeping modules wasn't enabled via `WithKeepModules(true)`.
// The map includes all modules loaded via the ModuleLoader, if one was used.
func (c *Compiler) ParsedModules() map[string]*Module {
	return c.parsedModules
}

func (c *Compiler) QueryCompiler() QueryCompiler {
	c.init()
	c0 := *c
	return newQueryCompiler(&c0)
}

// WithVirtual sets a custom virtual document checker on the compiler.
// The provided function will be called during rule index building to determine
// if additional refs should be considered virtual documents.
func (c *Compiler) WithVirtual(fn func(Ref) bool) *Compiler {
	c.injectedVirtual = fn
	return c
}

// Compile runs the compilation process on the input modules. The compiled
// version of the modules and associated data structures are stored on the
// compiler. If the compilation process fails for any reason, the compiler will
// contain a slice of errors.
func (c *Compiler) Compile(modules map[string]*Module) {

	c.init()
	c.compileModules(modules)
}

func (c *Compiler) compileModules(modules map[string]*Module) {

	if c.compileInPlace && c.keepModules {
		// In-place compiling mutates the given modules, so their unprocessed
		// form cannot be retained.
		c.err(newErrorString(CompileErr, nil, "WithCompileInPlace and WithKeepModules cannot be combined"))
		return
	}

	c.Modules = make(map[string]*Module, len(modules))
	c.sorted = util.KeysSorted(modules)

	if c.keepModules {
		c.parsedModules = make(map[string]*Module, len(modules))
	} else {
		c.parsedModules = nil
	}

	for k, v := range modules {
		if c.compileInPlace {
			c.Modules[k] = v
		} else {
			c.Modules[k] = v.Copy()
		}
		if c.parsedModules != nil {
			c.parsedModules[k] = v
		}
	}

	c.compile()
}

// WithSchemas sets a schemaSet to the compiler
func (c *Compiler) WithSchemas(schemas *SchemaSet) *Compiler {
	c.schemaSet = schemas
	return c
}

// Failed returns true if a compilation error has been encountered.
func (c *Compiler) Failed() bool {
	return len(c.Errors) > 0
}

// ComprehensionIndex returns a data structure specifying how to index comprehension
// results so that callers do not have to recompute the comprehension more than once.
// If no index is found, returns nil.
func (c *Compiler) ComprehensionIndex(term *Term) *ComprehensionIndex {
	return c.comprehensionIndices[term]
}

// GetArity returns the number of args a function referred to by ref takes. If
// ref refers to built-in function, the built-in declaration is consulted,
// otherwise, the ref is used to perform a ruleset lookup.
func (c *Compiler) GetArity(ref Ref) int {
	if bi := c.builtins[ref.String()]; bi != nil {
		return bi.Decl.Arity()
	}
	rules := c.GetRulesExact(ref)
	if len(rules) == 0 {
		if arity, ok := c.externalArity[ref.String()]; ok {
			return arity
		}
		return -1
	}
	return len(rules[0].Head.Args)
}

// GetRulesExact returns a slice of rules referred to by the reference.
//
// E.g., given the following module:
//
//		package a.b.c
//
//		p[k] = v { ... }    # rule1
//	 p[k1] = v1 { ... }  # rule2
//
// The following calls yield the rules on the right.
//
//	GetRulesExact("data.a.b.c.p")   => [rule1, rule2]
//	GetRulesExact("data.a.b.c.p.x") => nil
//	GetRulesExact("data.a.b.c")     => nil
func (c *Compiler) GetRulesExact(ref Ref) (rules []*Rule) {
	node := c.RuleTree

	for _, x := range ref {
		if node = node.Child(x.Value); node == nil {
			return nil
		}
	}

	return node.Values
}

// GetRulesForVirtualDocument returns a slice of rules that produce the virtual
// document referred to by the reference.
//
// E.g., given the following module:
//
//		package a.b.c
//
//		p[k] = v { ... }    # rule1
//	 p[k1] = v1 { ... }  # rule2
//
// The following calls yield the rules on the right.
//
//	GetRulesForVirtualDocument("data.a.b.c.p")   => [rule1, rule2]
//	GetRulesForVirtualDocument("data.a.b.c.p.x") => [rule1, rule2]
//	GetRulesForVirtualDocument("data.a.b.c")     => nil
func (c *Compiler) GetRulesForVirtualDocument(ref Ref) (rules []*Rule) {

	node := c.RuleTree

	for _, x := range ref {
		if node = node.Child(x.Value); node == nil {
			return nil
		}
		if len(node.Values) > 0 {
			return node.Values
		}
	}

	return node.Values
}

// GetRulesWithPrefix returns a slice of rules that share the prefix ref.
//
// E.g., given the following module:
//
//	package a.b.c
//
//	p[x] = y { ... }  # rule1
//	p[k] = v { ... }  # rule2
//	q { ... }         # rule3
//
// The following calls yield the rules on the right.
//
//	GetRulesWithPrefix("data.a.b.c.p")   => [rule1, rule2]
//	GetRulesWithPrefix("data.a.b.c.p.a") => nil
//	GetRulesWithPrefix("data.a.b.c")     => [rule1, rule2, rule3]
func (c *Compiler) GetRulesWithPrefix(ref Ref) (rules []*Rule) {

	node := c.RuleTree

	for _, x := range ref {
		if node = node.Child(x.Value); node == nil {
			return nil
		}
	}

	var acc func(node *TreeNode)

	acc = func(node *TreeNode) {
		rules = append(rules, node.Values...)
		for _, child := range node.Children {
			if child.Hide {
				continue
			}
			acc(child)
		}
	}

	acc(node)

	return rules
}

// GetRules returns a slice of rules that are referred to by ref.
//
// E.g., given the following module:
//
//	package a.b.c
//
//	p[x] = y { q[x] = y; ... } # rule1
//	q[x] = y { ... }           # rule2
//
// The following calls yield the rules on the right.
//
//	GetRules("data.a.b.c.p")	=> [rule1]
//	GetRules("data.a.b.c.p.x")	=> [rule1]
//	GetRules("data.a.b.c.q")	=> [rule2]
//	GetRules("data.a.b.c")		=> [rule1, rule2]
//	GetRules("data.a.b.d")		=> nil
func (c *Compiler) GetRules(ref Ref) []*Rule {
	virt := c.GetRulesForVirtualDocument(ref)
	pref := c.GetRulesWithPrefix(ref)

	set := make(map[*Rule]struct{}, len(virt)+len(pref))
	insertRules(set, virt)
	insertRules(set, pref)

	return util.Keys(set)
}

// GetRulesDynamic returns a slice of rules that could be referred to by a ref.
//
// Deprecated: use GetRulesDynamicWithOpts
func (c *Compiler) GetRulesDynamic(ref Ref) []*Rule {
	return c.GetRulesDynamicWithOpts(ref, RulesOptions{})
}

// GetRulesDynamicWithOpts returns a slice of rules that could be referred to by
// a ref.
// When parts of the ref are statically known, we use that information to narrow
// down which rules the ref could refer to, but in the most general case this
// will be an over-approximation.
//
// E.g., given the following modules:
//
//	package a.b.c
//
//	r1 = 1  # rule1
//
// and:
//
//	package a.d.c
//
//	r2 = 2  # rule2
//
// The following calls yield the rules on the right.
//
//	GetRulesDynamicWithOpts("data.a[x].c[y]", opts) => [rule1, rule2]
//	GetRulesDynamicWithOpts("data.a[x].c.r2", opts) => [rule2]
//	GetRulesDynamicWithOpts("data.a.b[x][y]", opts) => [rule1]
//
// Using the RulesOptions parameter, the inclusion of hidden modules can be
// controlled:
//
// With
//
//	package system.main
//
//	r3 = 3 # rule3
//
// We'd get this result:
//
//	GetRulesDynamicWithOpts("data[x]", RulesOptions{IncludeHiddenModules: true}) => [rule1, rule2, rule3]
//
// Without the options, it would be excluded.
func (c *Compiler) GetRulesDynamicWithOpts(ref Ref, opts RulesOptions) []*Rule {
	node := c.RuleTree
	set := map[*Rule]struct{}{}
	var walk func(*TreeNode, int)
	walk = func(node *TreeNode, i int) {
		switch {
		case i >= len(ref):
			// We've reached the end of the reference and want to collect everything
			// under this "prefix".
			node.DepthFirst(func(descendant *TreeNode) bool {
				insertRules(set, descendant.Values)
				if opts.IncludeHiddenModules {
					return false
				}
				return descendant.Hide
			})

		case i == 0 || IsConstant(ref[i].Value):
			// The head of the ref is always grounded.  In case another part of the
			// ref is also grounded, we can lookup the exact child.  If it's not found
			// we can immediately return...
			if child := node.Child(ref[i].Value); child != nil {
				if len(child.Values) > 0 {
					// Add any rules at this position
					insertRulesIntersecting(set, child.Values, ref, i+1)
				}
				// There might still be "sub-rules" contributing key-value "overrides" for e.g. partial object rules, continue walking
				walk(child, i+1)
			} else {
				return
			}

		default:
			// This part of the ref is a dynamic term.  We can't know what it refers
			// to and will just need to try all of the children.
			for _, child := range node.Children {
				if child.Hide && !opts.IncludeHiddenModules {
					continue
				}
				insertRulesIntersecting(set, child.Values, ref, i+1)
				walk(child, i+1)
			}
		}
	}

	walk(node, 0)
	return util.Keys(set)
}

// Utility: add all rule values to the set.
func insertRules(set map[*Rule]struct{}, rules []*Rule) {
	for _, rule := range rules {
		set[rule] = struct{}{}
	}
}

// insertRulesIntersecting adds the rules whose refs could still intersect ref
// beyond position i. Rules with general refs are all stored at the ground
// prefix of their ref, so a rule like data.a.p[x].foo.bar sits at data.a.p
// alongside data.a.p[x].foo.baz. Without comparing the remaining parts, a ref
// to one of them would appear to refer to both.
func insertRulesIntersecting(set map[*Rule]struct{}, rules []*Rule, ref Ref, i int) {
	for _, rule := range rules {
		if refsMayIntersect(rule.Ref(), ref, i) {
			set[rule] = struct{}{}
		}
	}
}

// refsMayIntersect compares a and b from position i onwards, treating parts
// that aren't statically known as matching anything.
func refsMayIntersect(a, b Ref, i int) bool {
	for ; i < len(a) && i < len(b); i++ {
		x, y := a[i].Value, b[i].Value
		if IsConstant(x) && IsConstant(y) && x.Compare(y) != 0 {
			return false
		}
	}
	return true
}

// RuleIndex returns a RuleIndex built for the rule set referred to by path.
// The path must refer to the rule set exactly, i.e., given a rule set at path
// data.a.b.c.p, refs data.a.b.c.p.x and data.a.b.c would not return a
// RuleIndex built for the rule.
func (c *Compiler) RuleIndex(path Ref) RuleIndex {
	if node := c.RuleTree.Find(path); node != nil {
		return node.Index
	}
	return nil
}

// PassesTypeCheck determines whether the given body passes type checking
func (c *Compiler) PassesTypeCheck(body Body) bool {
	checker := newTypeChecker().WithSchemaSet(c.schemaSet).WithInputType(c.inputType)
	env := c.TypeEnv
	_, errs := checker.CheckBody(env, body)
	return len(errs) == 0
}

// PassesTypeCheckRules determines whether the given rules passes type checking
func (c *Compiler) PassesTypeCheckRules(rules []*Rule) Errors {
	elems := util.ToSliceOf[util.T](rules)

	// Load the global input schema if one was provided.
	if c.schemaSet != nil {
		if schema := c.schemaSet.Get(SchemaRootRef); schema != nil {

			var allowNet []string
			if c.capabilities != nil {
				allowNet = c.capabilities.AllowNet
			}

			tpe, err := loadSchema(schema, allowNet)
			if err != nil {
				return Errors{newErrorString(TypeErr, nil, err.Error())}
			}
			c.inputType = tpe
		}
	}

	var as *AnnotationSet
	if c.useTypeCheckAnnotations {
		as = c.annotationSet
	}

	checker := newTypeChecker().WithSchemaSet(c.schemaSet).WithInputType(c.inputType)

	if c.TypeEnv == nil {
		if c.capabilities == nil {
			c.capabilities = CapabilitiesForThisVersion()
		}

		c.builtins = make(map[string]*Builtin, len(c.capabilities.Builtins)+len(c.customBuiltins))

		for _, bi := range c.capabilities.Builtins {
			c.builtins[bi.Name] = bi
		}

		maps.Copy(c.builtins, c.customBuiltins)

		c.TypeEnv = checker.Env(c.builtins)
	}

	_, errs := checker.CheckTypes(c.TypeEnv, elems, as)
	return errs
}

// ModuleLoader defines the interface that callers can implement to enable lazy
// loading of modules during compilation.
type ModuleLoader func(resolved map[string]*Module) (parsed map[string]*Module, err error)

// WithModuleLoader sets f as the ModuleLoader on the compiler.
//
// The compiler will invoke the ModuleLoader after resolving all references in
// the current set of input modules. The ModuleLoader can return a new
// collection of parsed modules that are to be included in the compilation
// process. This process will repeat until the ModuleLoader returns an empty
// collection or an error. If an error is returned, compilation will stop
// immediately.
func (c *Compiler) WithModuleLoader(f ModuleLoader) *Compiler {
	c.moduleLoader = f
	return c
}

// WithExternalSource registers an external rule source for the given package
// reference. When rules under this package are queried via RuleIndex, the
// external source will be invoked to fetch all rules for the package. The
// fetched rules are cached so the external source is only called once per
// package.
//
// The package reference should be a fully qualified path (e.g., data.foo.bar).
// All rule queries under this package will be handled by the external source.
func (c *Compiler) WithExternalSource(packageRef Ref, source ExternalRuleSource) *Compiler {
	c.externalSources.Put(packageRef, source)
	return c
}

// WithDefaultRegoVersion sets the default Rego version to use when a module doesn't specify one;
// such as when it's hand-crafted instead of parsed.
func (c *Compiler) WithDefaultRegoVersion(regoVersion RegoVersion) *Compiler {
	c.defaultRegoVersion = regoVersion
	return c
}

// buildExecutionPlan creates the unified list of stages to execute, including
// both main stages and "after" stages, with filtering applied.
func (c *Compiler) buildExecutionPlan() *executionPlan {
	plan := &executionPlan{
		stages: make([]plannedStage, 0, len(c.stages)*2),
	}

	for _, s := range c.stages {
		if _, skip := c.skipStages[s.name]; skip {
			continue
		}

		plan.stages = append(plan.stages, plannedStage{name: string(s.name), metricName: s.metricName, f: s.f})

		for _, a := range c.after[string(s.name)] {
			if _, skip := c.skipStages[StageID(a.Name)]; skip {
				continue
			}

			afterStage := a // Capture variables in closure properly
			plan.stages = append(plan.stages, plannedStage{
				name:       afterStage.Name,
				metricName: afterStage.MetricName,
				f: func() {
					if err := afterStage.Stage(c); err != nil {
						c.err(err)
					}
				},
			})
		}
	}

	return plan
}

// getOrBuildPlan ensures we have a valid execution plan.
func (c *Compiler) getOrBuildPlan() *executionPlan {
	c.plan = util.Or(c.plan, c.buildExecutionPlan)
	return c.plan
}

// StagesToRun returns the list of stage IDs that will be executed during
// compilation, in execution order. This includes both main stages and any
// registered "after" stages.
func (c *Compiler) StagesToRun() []StageID {
	plan := c.getOrBuildPlan()
	result := make([]StageID, len(plan.stages))
	for i, s := range plan.stages {
		result[i] = StageID(s.name)
	}
	return result
}

func (c *Compiler) counterAdd(name string, n uint64) {
	if c.metrics == nil {
		return
	}
	c.metrics.Counter(name).Add(n)
}

func (c *Compiler) buildRuleIndices() {
	c.RuleTree.DepthFirst(func(node *TreeNode) bool {
		if len(node.Values) == 0 && node.External == nil {
			return false
		}
		if node.External != nil {
			// Skip external sources - they build indices dynamically
			return true
		}
		rules := node.Values // must be len > 0 here
		if index, ok := c.lazyIndex(rules); ok {
			node.Index = index
			return false
		}
		hasNonGroundRef := false
		for _, r := range rules {
			hasNonGroundRef = !r.Head.Ref().IsGround()
			if hasNonGroundRef {
				break
			}
		}

		if hasNonGroundRef {
			// Collect children to ensure that all rules within the extent of a rule with a general ref
			// are found on the same index. E.g. the following rules should be indexed under data.a.b.c:
			//
			// package a
			// b.c[x].e := 1 { x := input.x }
			// b.c.d := 2
			// b.c.d2.e[x] := 3 { x := input.x }
			// Cleared rather than truncated: rules aliases node.Values, which the
			// walk hands back along with everything below it.
			rules = nil
			node.DepthFirst(func(c *TreeNode) bool {
				rules = append(rules, c.Values...)
				return false
			})
		}

		index := newBaseDocEqIndex(c.isVirtual)
		if index.Build(rules) {
			node.Index = index
		}
		return hasNonGroundRef // currently, we don't allow those branches to go deeper
	})
}

func (c *Compiler) buildComprehensionIndices() {
	vis := varVisitorPool.Get()

	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(r *Rule) bool {
			vis = vis.Clear()
			vis.vars.Update(ReservedVars)
			if len(r.Head.Args) > 0 {
				vis.WithParams(VarVisitorParams{SkipWildcardVars: true}).WalkArgs(r.Head.Args)
			}
			n := buildComprehensionIndices(c.debug, c.GetArity, vis.vars, c.RewrittenVars, r.Body, c.comprehensionIndices)
			c.counterAdd(compileStageComprehensionIndexBuild, n)
			return false
		})
	}

	varVisitorPool.Put(vis)
}

// buildRequiredCapabilities updates the required capabilities on the compiler
// to include any keyword and feature dependencies present in the modules. The
// built-in function dependencies will have already been added by the type
// checker.
func (c *Compiler) buildRequiredCapabilities() {
	features := map[string]struct{}{}

	// extract required keywords from modules
	var keywords keyword.Bits

	for _, name := range c.sorted {
		baseline := c.moduleRegoVersion(c.Modules[name]).Min()
		for _, imp := range c.imports[name] {
			path := imp.Path.Value.(Ref)
			switch {
			case path.Equal(RegoV1CompatibleRef):
				if baseline.level() < RegoV1.level() {
					features[FeatureRegoV1Import] = struct{}{}
				}
			case path.Equal(RegoV2CompatibleRef):
				if baseline.level() < RegoV2.level() {
					features[FeatureRegoV2Import] = struct{}{}
				}
			case path.HasPrefix(futureKeywordsPrefix):
				if importable := futureKeywordsForBaseline(baseline); len(path) == 2 {
					keywords |= importable
				} else if kw := keyword.Named(path[2].Value.(String)); importable.Has(kw) {
					keywords |= kw
				}
			}
		}
	}

	c.Required.FutureKeywords = keywords.Names()

	// extract required features from modules

	for _, name := range c.sorted {
		mod := c.Modules[name]

		switch c.moduleRegoVersion(mod).Min() {
		case RegoV2:
			features[FeatureRegoV2] = struct{}{}
		case RegoV1:
			features[FeatureRegoV1] = struct{}{}
		default:
			for _, rule := range mod.Rules {
				refLen := len(rule.Head.Reference)
				if refLen >= 3 {
					if refLen > len(rule.Head.Reference.ConstantPrefix()) {
						features[FeatureRefHeads] = struct{}{}
					} else {
						features[FeatureRefHeadStringPrefixes] = struct{}{}
					}
				}
			}
		}
	}

	for i, bi := range c.Required.Builtins {
		c.Required.Builtins[i] = bi.Minimal()

		if bi.Name == InternalTemplateString.Name {
			features[FeatureTemplateStrings] = struct{}{}
		}
	}

	c.Required.Features = util.KeysSorted(features)
}

// checkRecursion ensures that there are no recursive definitions, i.e., there are
// no cycles in the Graph.
func (c *Compiler) checkRecursion() {
	// A successful sort means there is no cycle. This avoids a DFS per rule.
	if _, ok := c.Graph.Sort(); ok {
		return
	}

	eq := func(a, b util.T) bool {
		return a.(*Rule) == b.(*Rule)
	}
	gt := NewGraphTraversal(c.Graph)

	c.RuleTree.DepthFirst(func(node *TreeNode) bool {
		for _, rule := range node.Values {
			for node := rule; node != nil; node = node.Else {
				c.checkSelfPath(gt, node.Loc(), eq, node, node)
			}
		}
		return false
	})
}

// checkSelfPath reports a cycle from a back to b. A cycle that passes through a
// ref's variable term is only reported as possible: the compiler cannot tell
// whether the variable ever selects the rule that closes it.
func (c *Compiler) checkSelfPath(gt *GraphTraversal, loc *Location, eq func(a, b util.T) bool, a, b util.T) {
	gt.clear(c.Graph)
	p := util.DFSPath(gt, eq, a, b)
	if len(p) == 0 {
		return
	}

	rw := rewriteRefErrVars(c.localvargen.subjects, c.RewrittenVars)

	msg := "rule %v is recursive: %v"
	var cause string
	if !c.Graph.isStatic(p) {
		// The search above may have found a dynamic cycle ahead of a static one.
		gt.clear(c.Graph)
		if sp := util.DFSPath(staticGraphTraversal{gt}, eq, a, b); len(sp) > 0 {
			p = sp
		} else {
			msg = "rule %v may be recursive: %v"
			cause = c.Graph.dynamicCause(rw, p)
		}
	}

	n := make([]string, 0, len(p))
	for _, x := range p {
		n = append(n, astNodeToString(rw, x))
	}
	c.err(NewError(RecursionErr, loc, msg+cause, astNodeToString(rw, a), strings.Join(n, " -> ")))
}

// maxCauseConditions bounds how many term conditions a recursion error spells
// out. Past it, the error only names the ref.
const maxCauseConditions = 2

// dynamicCause describes the first dynamic edge on path: the ref that closes
// the cycle and, where short enough, the values its terms need for that.
func (g *Graph) dynamicCause(rw varRewriter, path []util.T) string {
	for i := 1; i < len(path); i++ {
		edge := g.dynamicCauseOf(path[i-1], path[i])
		if edge == nil {
			continue
		}

		// Past the target's length, the ref only reads from the rule's value.
		target := path[i].(*Rule)
		ref := rw(edge.ref[:min(len(edge.ref), len(target.Ref()))].CopyNonGround())

		var b strings.Builder
		b.WriteString(" (")
		b.WriteString(ref.String())
		if i > 1 {
			b.WriteString(" in ")
			b.WriteString(astNodeToString(rw, path[i-1]))
		}

		var positions []int
		refSelectsRule(edge.sel, target, edge.bound, &positions)
		conds, ok := causeConditions(ref, target.Ref(), positions)
		unchecked := uncheckedCondition(edge, conds)

		switch {
		case !ok || unchecked != nil || len(conds) == 0 || len(conds) > maxCauseConditions:
			b.WriteString(" could refer to ")
			b.WriteString(astNodeToString(rw, target))
		default:
			b.WriteString(" refers to ")
			b.WriteString(astNodeToString(rw, target))
			for j, cond := range conds {
				if j == 0 {
					b.WriteString(" if ")
				} else {
					b.WriteString(" and ")
				}
				fmt.Fprintf(&b, "%v is %v", cond.term, cond.value)
				if note := originNote(rw, edge, path[i-1].(*Rule), cond); note != "" {
					b.WriteString(" (")
					b.WriteString(note)
					b.WriteString(")")
				}
			}
		}
		b.WriteString(")")

		return b.String()
	}

	return ""
}

// causeCondition is the term at pos of a ref, shown with rewritten vars, and
// the value it needs to select a rule.
type causeCondition struct {
	pos         int
	term, value *Term
}

// causeConditions pairs the terms of ref at positions with the values ruleRef
// needs there, once per term. A term needing two values can't select ruleRef,
// so there is no condition to give.
func causeConditions(ref, ruleRef Ref, positions []int) ([]causeCondition, bool) {
	conds := make([]causeCondition, 0, len(positions))

	for _, pos := range positions {
		i := slices.IndexFunc(conds, func(c causeCondition) bool { return c.term.Equal(ref[pos]) })
		switch {
		case i < 0:
			conds = append(conds, causeCondition{pos: pos, term: ref[pos], value: ruleRef[pos]})
		case !conds[i].value.Equal(ruleRef[pos]):
			return nil, false
		}
	}

	return conds, true
}

type originKind uint8

const (
	originInput originKind = iota + 1
	originRule
	originCollection
	originBuiltin
	originHeadKey
	originHeadArg
)

// varOrigin is where a variable gets its value.
type varOrigin struct {
	kind       originKind
	ref        Ref   // originInput, originRule
	collection Value // originCollection
	builtin    string
}

// maxOriginMembers bounds how many values of a collection an error lists.
const maxOriginMembers = 5

// originNote says where cond's term gets its value, if that is known.
func originNote(rw varRewriter, edge *dynamicEdge, rule *Rule, cond causeCondition) string {
	switch v := edge.ref[cond.pos].Value.(type) {
	case Ref:
		if v.HasPrefix(DefaultRootRef) {
			return "rule values aren't known at compile time"
		}
		return ""
	case Var:
		o, ok := edge.origins[v]
		if !ok {
			return ""
		}

		switch o.kind {
		case originInput:
			return fmt.Sprintf("%v comes from %v", cond.term, rw(o.ref.CopyNonGround()))
		case originRule:
			return fmt.Sprintf("%v comes from rule %v, whose value isn't known at compile time", cond.term, o.ref)
		case originCollection:
			members, _ := valueMembers(o.collection)
			if len(members) > maxOriginMembers {
				return fmt.Sprintf("%v is one of %d values", cond.term, len(members))
			}
			return fmt.Sprintf("%v is one of %v", cond.term, o.collection)
		case originBuiltin:
			return fmt.Sprintf("%v is computed by %v", cond.term, o.builtin)
		case originHeadKey:
			return fmt.Sprintf("%v is a key of %v", cond.term, astNodeToString(rw, rule))
		case originHeadArg:
			return fmt.Sprintf("%v is an argument of %v", cond.term, astNodeToString(rw, rule))
		}
	}

	return ""
}

// uncheckedCondition returns a condition on a variable that can't hold the
// value: one from a collection that doesn't hold it, as narrowing gave up on
// the collection, or one computed by a builtin whose result type rules it out.
// The condition can't be met as stated.
func uncheckedCondition(edge *dynamicEdge, conds []causeCondition) *causeCondition {
	for i, cond := range conds {
		v, ok := edge.ref[cond.pos].Value.(Var)
		if !ok {
			continue
		}
		o, ok := edge.origins[v]
		if !ok {
			continue
		}

		switch o.kind {
		case originCollection:
			members, _ := valueMembers(o.collection)
			if !slices.ContainsFunc(members, func(m Value) bool { return m.Compare(cond.value.Value) == 0 }) {
				return &conds[i]
			}
		case originBuiltin:
			if !builtinMayReturn(o.builtin, cond.value.Value) {
				return &conds[i]
			}
		}
	}

	return nil
}

// builtinMayReturn reports whether the builtin name's declared result type
// admits the scalar value. Anything it can't tell is admitted.
func builtinMayReturn(name string, value Value) bool {
	bi, ok := BuiltinMap[name]
	if !ok || bi.Decl.Result() == nil {
		return true
	}

	var tpe types.Type
	switch value.(type) {
	case Null:
		tpe = types.Nl
	case Boolean:
		tpe = types.B
	case Number:
		tpe = types.N
	case String:
		tpe = types.S
	default:
		return true
	}

	return types.Contains(bi.Decl.Result(), tpe)
}

// varOrigins finds where the variables in ref, in the body expression at index,
// get their values: from the rule's head, or the expressions ahead of it. It
// runs as the graph is built, before later stages rewrite the rule's body.
func varOrigins(rule *Rule, index int, ref Ref) map[Var]varOrigin {
	bindings := map[Var]*Term{}
	outputs := map[Var]string{}

	for _, expr := range rule.Body[:min(index, len(rule.Body))] {
		if expr.Negated || len(expr.With) > 0 {
			continue
		}

		if expr.IsEquality() {
			lhs, rhs := expr.Operand(0), expr.Operand(1)
			if v, ok := lhs.Value.(Var); ok {
				if _, seen := bindings[v]; !seen {
					bindings[v] = rhs
				}
			}
			if v, ok := rhs.Value.(Var); ok {
				if _, seen := bindings[v]; !seen {
					bindings[v] = lhs
				}
			}
			continue
		}

		// A builtin's output is its extra, last operand.
		if !expr.IsCall() {
			continue
		}
		name := expr.Operator().String()
		bi, ok := BuiltinMap[name]
		operands := expr.Operands()
		if !ok || len(operands) != len(bi.Decl.FuncArgs().Args)+1 {
			continue
		}
		if v, ok := operands[len(operands)-1].Value.(Var); ok {
			outputs[v] = name
		}
	}

	head := map[Var]originKind{}
	for _, t := range rule.Head.Ref()[1:] {
		if v, ok := t.Value.(Var); ok {
			head[v] = originHeadKey
		}
	}
	if rule.Head.Key != nil {
		if v, ok := rule.Head.Key.Value.(Var); ok {
			head[v] = originHeadKey
		}
	}
	for _, t := range rule.Head.Args {
		if v, ok := t.Value.(Var); ok {
			head[v] = originHeadArg
		}
	}

	// A binding chain is followed only as far as it can be in a body of this
	// size; anything longer loops.
	var resolve func(v Var, depth int) (varOrigin, bool)
	resolve = func(v Var, depth int) (varOrigin, bool) {
		if depth > len(rule.Body) {
			return varOrigin{}, false
		}

		if name, ok := outputs[v]; ok {
			return varOrigin{kind: originBuiltin, builtin: name}, true
		}

		if t, ok := bindings[v]; ok {
			switch x := t.Value.(type) {
			case Var:
				return resolve(x, depth+1)
			case Ref:
				// Show where values come from, not the index the body reads them by.
				switch {
				case x.HasPrefix(InputRootRef):
					return varOrigin{kind: originInput, ref: x.ConstantPrefix().CopyNonGround()}, true
				case x.HasPrefix(DefaultRootRef):
					return varOrigin{kind: originRule, ref: x.ConstantPrefix().CopyNonGround()}, true
				case len(x) == 2 && !IsConstant(x[1].Value):
					if c, ok := collectionValue(x[0], bindings, depth); ok {
						return varOrigin{kind: originCollection, collection: c}, true
					}
				}
			}
		}

		if kind, ok := head[v]; ok {
			return varOrigin{kind: kind}, true
		}

		return varOrigin{}, false
	}

	origins := map[Var]varOrigin{}
	for _, t := range ref[1:] {
		if v, ok := t.Value.(Var); ok {
			if o, ok := resolve(v, 0); ok {
				origins[v] = o
			}
		}
	}

	return origins
}

// collectionValue resolves term to a constant collection, directly or through
// a variable bound to one.
func collectionValue(term *Term, bindings map[Var]*Term, depth int) (Value, bool) {
	for ; depth <= len(bindings); depth++ {
		v, ok := term.Value.(Var)
		if !ok {
			break
		}
		if term, ok = bindings[v]; !ok {
			return nil, false
		}
	}

	switch term.Value.(type) {
	case *Array, Set, Object:
		if IsConstant(term.Value) {
			return term.Value, true
		}
	}

	return nil, false
}

func astNodeToString(rw varRewriter, x any) string {
	return rw(x.(*Rule).Ref().CopyNonGround()).String() // varRewriter operates in-place
}

// checkRuleConflicts ensures that rules definitions are not in conflict.
func (c *Compiler) checkRuleConflicts() {
	rw := rewriteRefErrVars(c.localvargen.subjects, c.RewrittenVars)

	c.RuleTree.DepthFirst(func(node *TreeNode) bool {
		if len(node.Values) == 0 {
			return false // go deeper
		}

		rules := node.Values
		if len(rules) == 0 {
			return true // ?? right
		}
		kinds := make(map[RuleKind]struct{}, len(rules))
		completeRules := 0
		partialRules := 0
		// `p contains x` (set) vs `p[k] contains v` (object of sets): a mix is a conflict.
		var hasMultiValueSet bool
		var hasMultiValueObject bool
		arities := make(map[int]struct{}, len(rules))
		// Only rendered on error, so a compile without conflicts pays nothing for it.
		name := func() string { return rw(rules[len(rules)-1].Ref()).String() }
		var conflicts []ruleRef
		defaultRules := make([]*Rule, 0)

		for _, rule := range rules {
			r := rule
			ref := r.Ref()
			kind := r.Head.RuleKind()
			kinds[kind] = struct{}{}
			arities[len(r.Head.Args)] = struct{}{}
			if r.Default {
				defaultRules = append(defaultRules, r)
			}

			// Single-value rules may not have any other rules in their extent.
			// Rules with vars in their ref are allowed to have rules inside their extent.
			// Only the ground portion (terms before the first var term) of a rule's ref is considered when determining
			// whether it's inside the extent of another (c.RuleTree is organized this way already).
			// These pairs are invalid:
			//
			//   data.p.q.r { true }          # data.p.q is { "r": true }
			//   data.p.q.r.s { true }
			//
			//   data.p.q.r { true }
			//   data.p.q.r[s].t { s = input.key }
			//
			// But this is allowed:
			//
			//   data.p.q.r { true }
			//   data.p.q[r].s.t { r = input.key }
			//
			//   data.p[r] := x { r = input.key; x = input.bar }
			//   data.p.q[r] := x { r = input.key; x = input.bar }
			//
			//   data.p.q[r] { r := input.r }
			//   data.p.q.r.s { true }
			//
			//   data.p.q[r] = 1 { r := "r" }
			//   data.p.q.s = 2
			//
			//   data.p[q][r] { q := input.q; r := input.r }
			//   data.p.q.r { true }
			//
			//   data.p.q[r] { r := input.r }
			//   data.p[q].r { q := input.q }
			//
			//   data.p.q[r][s] { r := input.r; s := input.s }
			//   data.p[q].r.s { q := input.q }

			if ref.IsGround() && len(node.Children) > 0 {
				conflicts = node.flattenChildren()
			}

			if kind == SingleValue && r.Head.Ref().IsGround() {
				completeRules++
			} else {
				partialRules++
			}

			if kind == MultiValue {
				// A ground ref ends at the node (set); a longer one extends past it (object).
				if ref.IsGround() {
					hasMultiValueSet = true
				} else {
					hasMultiValueObject = true
				}
			}
		}

		// Functions cannot exist within a rule's dynamic extent, as there is no valid
		// evaluation scenario for this right now: it will return an error or panic.
		// NB(sr): This is something we may overcome later -- but for now, it's better
		// to return an error than to fail in hard-to-understand ways.
		if conflicts == nil && len(node.Children) > 0 {
			for _, rule := range node.Values {
				if !rule.Ref().IsGround() {
					if funcConflicts := node.flattenChildFunctions(); len(funcConflicts) > 0 {
						conflicts = funcConflicts
					}
					break
				}
			}
		}

		switch {
		case conflicts != nil:
			return !c.err(NewError(TypeErr, rules[0].Loc(), "rule %v conflicts with%v", name(), formatConflict(conflicts, rw)))

		case (len(kinds) > 1 && mixedKindsOverlap(rules)) || len(arities) > 1 || (completeRules >= 1 && partialRules >= 1) || (hasMultiValueSet && hasMultiValueObject):
			return !c.err(NewError(TypeErr, rules[0].Loc(), "conflicting rules %v found", name()))

		case len(defaultRules) > 1:
			buf := append(append(append(make([]byte, 0, 64), "multiple default rules "...), name()...), " found at "...)
			buf, _ = defaultRules[0].Loc().AppendText(buf)

			for _, next := range defaultRules[1:] {
				buf, _ = next.Loc().AppendText(append(buf, ", "...))
			}

			return !c.err(&Error{
				Code:     TypeErr,
				Location: defaultRules[0].Module.Package.Loc(),
				Message:  util.ByteSliceToString(buf),
			})
		}

		return false
	})

	if c.pathExists != nil {
		for _, err := range CheckPathConflicts(c, c.pathExists) {
			c.err(err)
		}
	}

	// NOTE(sr): depthfirst might better use sorted for stable errs?
	c.ModuleTree.DepthFirst(func(node *ModuleTreeNode) bool {
		for _, mod := range node.Modules {
			for _, rule := range mod.Rules {
				ref := rule.Head.Reference.GroundPrefix()
				// Rules with a dynamic portion in their ref are exempted, as a conflict within the dynamic portion
				// can only be detected at eval-time.
				if len(ref) < len(rule.Head.Ref()) {
					continue
				}

				childNode, tail := node.find(ref)
				if childNode != nil && len(tail) == 0 {
					for _, childMod := range childNode.Modules {
						// Avoid recursively checking a module for equality unless we know it's a possible self-match.
						if childMod.Equal(mod) {
							continue // don't self-conflict
						}
						if !c.err(NewError(TypeErr, mod.Package.Loc(), "%v conflicts with rule %v defined at %v", childMod.Package, rule.Head.Ref(), rule.Loc())) {
							return true
						}
					}
				}
			}
		}
		return false
	})
}

func (c *Compiler) checkUndefinedFuncs() {
	c.inferExternalArities()
	for _, name := range c.sorted {
		c.err(checkUndefinedFuncs(c.TypeEnv, c.Modules[name], c.GetArity, c.RewrittenVars)...)
	}
	// Lazy rule sets were compiled without the functions they call outside their modules.
	for _, set := range c.lazySets {
		for _, ext := range set.Summary.External {
			if arity := c.GetArity(ext.Ref); arity != ext.Arity {
				c.err(externalArityError(set.Summary.Path, ext, arity))
			}
		}
	}
}

// inferExternalArities sets the arity of each external function called from its
// calls: exactly from one that the compiler gave an output var, else the fewest
// operands any call has, all taken as passed in. checkUndefinedFuncs then
// reports calls that don't fit it.
func (c *Compiler) inferExternalArities() {
	if c.externalFuncs == nil {
		return
	}
	exact, stated := map[string]int{}, map[string]int{}
	for _, name := range c.sorted {
		WalkExprs(c.Modules[name], func(expr *Expr) bool {
			if !expr.IsCall() || !c.isExternalCall(expr.Operator()) {
				return false
			}
			key, n := expr.Operator().String(), len(expr.Operands())
			if expr.Generated {
				if _, ok := exact[key]; !ok {
					exact[key] = n - 1
				}
			} else if prev, ok := stated[key]; !ok || n < prev {
				stated[key] = n
			}
			return false
		})
	}
	c.externalArity = stated
	maps.Copy(c.externalArity, exact)
}

func externalArityError(set Ref, ext ExternalFunction, arity int) *Error {
	if arity < 0 {
		return NewError(CompileErr, nil, "compiled rules of %v call %v, which is undefined", set, ext.Ref)
	}
	return NewError(CompileErr, nil, "compiled rules of %v call %v with arity %d, which has arity %d", set, ext.Ref, ext.Arity, arity)
}

func checkUndefinedFuncs(env *TypeEnv, x any, arity func(Ref) int, rwVars map[Var]Var) (errs Errors) {
	WalkExprs(x, func(expr *Expr) bool {
		if !expr.IsCall() {
			return false
		}
		ref := expr.Operator()
		if arity := arity(ref); arity >= 0 {
			operands := len(expr.Operands())
			if expr.Generated { // an output var was added
				if !expr.IsEquality() && operands != arity+1 {
					ref = rewriteVarsInRef(rwVars)(ref)
					errs = append(errs, arityMismatchError(env, ref, expr, arity, operands-1))
					return true
				}
			} else { // either output var or not
				if operands != arity && operands != arity+1 {
					ref = rewriteVarsInRef(rwVars)(ref)
					errs = append(errs, arityMismatchError(env, ref, expr, arity, operands))
					return true
				}
			}
			return false
		}
		ref = rewriteVarsInRef(rwVars)(ref)
		errs = append(errs, NewError(TypeErr, expr.Loc(), "undefined function %v", ref))
		return true
	})

	return errs
}

func arityMismatchError(env *TypeEnv, f Ref, expr *Expr, exp, act int) *Error {
	if want, ok := env.GetByRef(f).(*types.Function); ok { // generate richer error for built-in functions
		have := make([]types.Type, len(expr.Operands()))
		for i, op := range expr.Operands() {
			have[i] = env.GetByValue(op.Value)
		}
		return newArgError(expr.Loc(), f, "arity mismatch", have, want.NamedFuncArgs())
	}
	if act != 1 {
		return NewError(TypeErr, expr.Loc(), "function %v has arity %d, got %d arguments", f, exp, act)
	}
	return NewError(TypeErr, expr.Loc(), "function %v has arity %d, got %d argument", f, exp, act)
}

// checkSafetyRuleBodies ensures that variables appearing in negated expressions or non-target
// positions of built-in expressions will be bound when evaluating the rule from left
// to right, re-ordering as necessary.
func (c *Compiler) checkSafetyRuleBodies() {
	vis := varVisitorPool.Get()

	for _, name := range c.sorted {
		scopes := ruleScopes{module: c.Modules[name]}
		for _, rule := range c.Modules[name].Rules {
			WalkRules(rule, func(r *Rule) bool {
				vis = vis.Clear()
				// vis.vars == safe
				vis.vars.Update(ReservedVars)
				if len(r.Head.Args) > 0 {
					vis.WithParams(VarVisitorParams{SkipWildcardVars: true}).WalkArgs(r.Head.Args)
				}
				r.Body = c.checkBodySafety(vis.vars, r.Body, r, &scopes)
				return false
			})
		}
	}

	varVisitorPool.Put(vis)
}

func (c *Compiler) checkBodySafety(safe VarSet, b Body, r *Rule, scopes *ruleScopes) Body {
	reordered, unsafe := reorderBodyForSafety(c.builtins, c.GetArity, safe, b)
	if len(unsafe) == 0 {
		return reordered
	}
	if errs := safetyErrorSlice(unsafe, c.RewrittenVars, scopes.scope(r)); len(errs) > 0 {
		c.err(errs...)
		return b
	}
	return reordered
}

// checkSafetyRuleHeads ensures that variables appearing in the head of a
// rule also appear in the body.
func (c *Compiler) checkSafetyRuleHeads() {
	vis, hvs := varVisitorPool.Get(), varVisitorPool.Get()

	for _, name := range c.sorted {
		m := c.Modules[name]
		scopes := ruleScopes{module: m}
		WalkRules(m, func(r *Rule) bool {
			if headMayHaveVars(r.Head) {
				vis.Clear().WithParams(SafetyCheckVisitorParams).WalkBody(r.Body)
				if len(r.Head.Args) > 0 {
					vis.WithParams(VarVisitorParams{}).WalkArgs(r.Head.Args)
				}

				hvs.Clear().WithParams(VarVisitorParams{SkipRefHead: true}).Walk(r.Head)

				if hvs.vars.DiffCount(vis.vars) > 0 {
					unsafe := hvs.vars.Diff(vis.vars)
					for v := range unsafe {
						// vars is keyed by the original name, so the location must be
						// read before v is replaced with the rewritten one -- otherwise
						// the lookup misses and the error is reported without a location.
						loc := hvs.vars[v].Location
						if w, ok := c.RewrittenVars[v]; ok {
							v = w
						}
						if !v.IsGenerated() {
							if !c.err(NewError(UnsafeVarErr, loc, "var %v is unsafe%v", v, scopes.scope(r))) {
								return true
							}
						}
					}
				}
			}
			return false
		})
	}

	varVisitorPool.Put(vis, hvs)
}

func compileSchema(goSchema any, allowNet []string) (*gojsonschema.Schema, error) {
	var refLoader gojsonschema.JSONLoader
	sl := gojsonschema.NewSchemaLoader()
	sl.AllowNet = allowNet

	if goSchema != nil {
		refLoader = gojsonschema.NewGoLoader(goSchema)
	} else {
		return nil, errors.New("no schema as input to compile")
	}
	schemasCompiled, err := sl.Compile(refLoader)
	if err != nil {
		return nil, fmt.Errorf("unable to compile the schema: %w", err)
	}
	return schemasCompiled, nil
}

func mergeSchemas(schemas ...*gojsonschema.SubSchema) (*gojsonschema.SubSchema, error) {
	if len(schemas) == 0 {
		return nil, nil
	}
	var result = schemas[0]

	for i := range schemas {
		if len(schemas[i].PropertiesChildren) > 0 {
			if !schemas[i].Types.Contains("object") {
				if err := schemas[i].Types.Add("object"); err != nil {
					return nil, errors.New("unable to set the type in schemas")
				}
			}
		} else if len(schemas[i].ItemsChildren) > 0 {
			if !schemas[i].Types.Contains("array") {
				if err := schemas[i].Types.Add("array"); err != nil {
					return nil, errors.New("unable to set the type in schemas")
				}
			}
		}
	}

	for i := 1; i < len(schemas); i++ {
		if result.Types.String() != schemas[i].Types.String() {
			return nil, fmt.Errorf("unable to merge these schemas: type mismatch: %v and %v", result.Types.String(), schemas[i].Types.String())
		} else if result.Types.Contains("object") && len(result.PropertiesChildren) > 0 && schemas[i].Types.Contains("object") && len(schemas[i].PropertiesChildren) > 0 {
			result.PropertiesChildren = append(result.PropertiesChildren, schemas[i].PropertiesChildren...)
		} else if result.Types.Contains("array") && len(result.ItemsChildren) > 0 && schemas[i].Types.Contains("array") && len(schemas[i].ItemsChildren) > 0 {
			for j := range len(schemas[i].ItemsChildren) {
				if len(result.ItemsChildren)-1 < j && !(len(schemas[i].ItemsChildren)-1 < j) {
					result.ItemsChildren = append(result.ItemsChildren, schemas[i].ItemsChildren[j])
				}
				if result.ItemsChildren[j].Types.String() != schemas[i].ItemsChildren[j].Types.String() {
					return nil, errors.New("unable to merge these schemas")
				}
			}
		}
	}
	return result, nil
}

type schemaParser struct {
	definitionCache map[string]*cachedDef
}

type cachedDef struct {
	typ        types.Type
	rec        *types.Recursive
	processing bool
}

func newSchemaParser() *schemaParser {
	return &schemaParser{
		definitionCache: map[string]*cachedDef{},
	}
}

func (parser *schemaParser) parseSchema(schema any) (types.Type, error) {
	return parser.parseSchemaWithPropertyKey(schema, "")
}

func (parser *schemaParser) parseSchemaWithPropertyKey(schema any, propertyKey string) (result types.Type, err error) {
	subSchema, ok := schema.(*gojsonschema.SubSchema)
	if !ok {
		return nil, fmt.Errorf("unexpected schema type %v", subSchema)
	}

	// Handle referenced schemas, returns directly when a $ref is found
	if subSchema.RefSchema != nil {
		subSchemaStr := subSchema.Ref.String()
		if existing, ok := parser.definitionCache[subSchemaStr]; ok {
			if existing.processing {
				if existing.rec == nil {
					existing.rec = types.NewRecursive(subSchemaStr, nil)
				}
				return existing.rec, nil
			}
			return existing.typ, nil
		}
		return parser.parseSchemaWithPropertyKey(subSchema.RefSchema, subSchemaStr)
	}

	// Cache this $ref definition and finalize it via defer when parsing
	// completes. This allows recursive $refs to be detected: if a nested
	// $ref hits a definition that is still processing, we know it's a cycle.
	var def *cachedDef
	if propertyKey != "" {
		def = &cachedDef{processing: true}
		parser.definitionCache[propertyKey] = def
		defer func() {
			def.processing = false
			if result != nil && err == nil {
				def.typ = result
				if def.rec != nil {
					def.rec.SetType(result)
				}
			}
		}()
	}

	// Handle anyOf
	if subSchema.AnyOf != nil {
		var orType types.Type

		// If there is a core schema, find its type first
		if subSchema.Types.IsTyped() {
			copySchema := *subSchema
			copySchemaRef := &copySchema
			copySchemaRef.AnyOf = nil
			coreType, err := parser.parseSchema(copySchemaRef)
			if err != nil {
				return nil, fmt.Errorf("unexpected schema type %v: %w", subSchema, err)
			}

			// Only add Object type with static props to orType
			if objType, ok := coreType.(*types.Object); ok {
				if objType.StaticProperties() != nil && objType.DynamicProperties() == nil {
					orType = types.Or(orType, coreType)
				}
			}
		}

		// Iterate through every property of AnyOf and add it to orType
		for _, pSchema := range subSchema.AnyOf {
			newtype, err := parser.parseSchema(pSchema)
			if err != nil {
				return nil, fmt.Errorf("unexpected schema type %v: %w", pSchema, err)
			}
			orType = types.Or(newtype, orType)
		}

		return orType, nil
	}

	if subSchema.AllOf != nil {
		// Build the list of schemas to merge: resolve $refs and skip pure anyOf
		// wrappers that carry no explicit type or structure. Such schemas have an
		// "Undefined" type that would cause a spurious type-mismatch in mergeSchemas.
		subSchemaArray := make([]*gojsonschema.SubSchema, 0, len(subSchema.AllOf))
		for _, s := range subSchema.AllOf {
			for s.RefSchema != nil {
				s = s.RefSchema
			}
			if !s.Types.IsTyped() && s.AnyOf != nil && len(s.PropertiesChildren) == 0 && len(s.ItemsChildren) == 0 {
				continue
			}
			subSchemaArray = append(subSchemaArray, s)
		}
		if len(subSchemaArray) == 0 {
			return types.A, nil
		}
		allOfResult, err := mergeSchemas(subSchemaArray...)
		if err != nil {
			return nil, err
		}

		if subSchema.Types.IsTyped() {
			if (subSchema.Types.Contains("object") && allOfResult.Types.Contains("object")) || (subSchema.Types.Contains("array") && allOfResult.Types.Contains("array")) {
				objectOrArrayResult, err := mergeSchemas(allOfResult, subSchema)
				if err != nil {
					return nil, err
				}
				return parser.parseSchema(objectOrArrayResult)
			} else if subSchema.Types.String() != allOfResult.Types.String() {
				return nil, errors.New("unable to merge these schemas")
			}
		}
		return parser.parseSchema(allOfResult)
	}

	if subSchema.Types.IsTyped() {
		if subSchema.Types.Contains("boolean") {
			return types.B, nil

		} else if subSchema.Types.Contains("string") {
			return types.S, nil

		} else if subSchema.Types.Contains("integer") || subSchema.Types.Contains("number") {
			return types.N, nil

		} else if subSchema.Types.Contains("object") {
			if len(subSchema.PropertiesChildren) > 0 {
				properties := make([]*types.StaticProperty, 0, len(subSchema.PropertiesChildren))
				for _, pSchema := range subSchema.PropertiesChildren {
					newtype, err := parser.parseSchema(pSchema)
					if err != nil {
						return nil, fmt.Errorf("unexpected schema type %v: %w", pSchema, err)
					}
					properties = append(properties, types.NewStaticProperty(pSchema.Property, newtype))
				}
				return types.NewObject(properties, nil), nil
			}
			return types.NewObject(nil, types.NewDynamicProperty(types.A, types.A)), nil

		} else if subSchema.Types.Contains("array") {
			if len(subSchema.ItemsChildren) > 0 {
				if subSchema.ItemsChildrenIsSingleSchema {
					iSchema := subSchema.ItemsChildren[0]
					newtype, err := parser.parseSchema(iSchema)
					if err != nil {
						return nil, fmt.Errorf("unexpected schema type %v", iSchema)
					}
					return types.NewArray(nil, newtype), nil
				}
				newTypes := make([]types.Type, 0, len(subSchema.ItemsChildren))
				for i := 0; i != len(subSchema.ItemsChildren); i++ {
					iSchema := subSchema.ItemsChildren[i]
					newtype, err := parser.parseSchema(iSchema)
					if err != nil {
						return nil, fmt.Errorf("unexpected schema type %v", iSchema)
					}
					newTypes = append(newTypes, newtype)
				}
				return types.NewArray(newTypes, nil), nil
			}
			return types.NewArray(nil, types.A), nil
		}
	}

	// Assume types if not specified in schema
	if len(subSchema.PropertiesChildren) > 0 {
		if err := subSchema.Types.Add("object"); err == nil {
			return parser.parseSchema(subSchema)
		}
	} else if len(subSchema.ItemsChildren) > 0 {
		if err := subSchema.Types.Add("array"); err == nil {
			return parser.parseSchema(subSchema)
		}
	}

	return types.A, nil
}

func (c *Compiler) setAnnotationSet() {
	// Sorting modules by name for stable error reporting
	sorted := make([]*Module, len(c.Modules))
	for i, mName := range c.sorted {
		sorted[i] = c.Modules[mName]
	}

	as, errs := BuildAnnotationSet(sorted)
	for _, err := range errs {
		c.err(err)
	}
	c.annotationSet = as
}

// checkTypes runs the type checker on all rules. The type checker builds a
// TypeEnv that is stored on the compiler.
func (c *Compiler) checkTypes() {
	// Recursion is caught in earlier step, so this cannot fail.
	sorted, _ := c.Graph.Sort()
	env, sorted := c.seedLazyTypes(sorted)
	checker := newTypeChecker().
		WithAllowNet(c.capabilities.AllowNet).
		WithSchemaSet(c.schemaSet).
		WithInputType(c.inputType).
		WithBuiltins(c.builtins).
		WithRequiredCapabilities(c.Required).
		WithVarRewriter(rewriteRefErrVars(c.localvargen.subjects, c.RewrittenVars)).
		WithDedupedRefs(c.localvargen.dedupedRefs).
		WithDependentsResolver(c.dependentRuleRefs).
		WithDependenciesResolver(c.ruleDependencies).
		WithReplacedRules(c.replacedRules).
		WithFunctionRules(c.GetRulesExact).
		WithAllowUndefinedFunctionCalls(c.allowUndefinedFuncCalls).
		WithExternalFunctions(c.isExternalCall)
	var as *AnnotationSet
	if c.useTypeCheckAnnotations {
		as = c.annotationSet
	}
	env, errs := checker.CheckTypes(env, sorted, as)
	c.localvargen.dedupedRefs = nil
	c.errRecoverable(errs...)
	c.TypeEnv = env
	c.checkLazyBuiltins()
}

// replacedRules returns the rules that the with modifier of any module could replace.
func (c *Compiler) replacedRules() map[*Rule]struct{} {
	var rules map[*Rule]struct{}
	for _, module := range c.Modules {
		WalkWiths(module, func(w *With) bool {
			if ref, ok := w.Target.Value.(Ref); ok && ref.HasPrefix(DefaultRootRef) {
				for _, rule := range c.GetRulesDynamicWithOpts(ref, RulesOptions{IncludeHiddenModules: true}) {
					if rules == nil {
						rules = map[*Rule]struct{}{}
					}
					rules[rule] = struct{}{}
				}
			}
			return false
		})
	}
	return rules
}

// dependentRuleRefs returns the refs of the rules that ref could refer to,
// together with the refs of the rules that transitively depend on them.
func (c *Compiler) dependentRuleRefs(ref Ref) []Ref {
	if c.Graph == nil {
		return nil
	}

	rules := c.GetRulesDynamicWithOpts(ref, RulesOptions{IncludeHiddenModules: true})
	if len(rules) == 0 {
		return nil
	}

	refs := make([]Ref, 0, len(rules))
	visited := make(map[*Rule]struct{}, len(rules))

	var visit func(*Rule)
	visit = func(rule *Rule) {
		if _, ok := visited[rule]; ok {
			return
		}
		visited[rule] = struct{}{}
		refs = append(refs, rule.Ref().GroundPrefix())
		for dependent := range c.Graph.Dependents(rule) {
			visit(dependent.(*Rule))
		}
	}

	for _, rule := range rules {
		visit(rule)
	}

	return refs
}

// ruleDependencies returns the rules that ref could refer to, together with the
// rules that they transitively depend on.
func (c *Compiler) ruleDependencies(ref Ref) []*Rule {
	if c.Graph == nil {
		return nil
	}

	var rules []*Rule
	visited := map[*Rule]struct{}{}

	var visit func(*Rule)
	visit = func(rule *Rule) {
		if _, ok := visited[rule]; ok {
			return
		}
		visited[rule] = struct{}{}
		rules = append(rules, rule)
		for dependency := range c.Graph.Dependencies(rule) {
			visit(dependency.(*Rule))
		}
	}

	for _, rule := range c.GetRulesDynamicWithOpts(ref, RulesOptions{IncludeHiddenModules: true}) {
		// Else clauses are rules of their own.
		for r := rule; r != nil; r = r.Else {
			visit(r)
		}
	}

	return rules
}

func (c *Compiler) checkUnsafeBuiltins() {
	if len(c.unsafeBuiltinsMap) == 0 {
		return
	}

	for _, name := range c.sorted {
		c.errRecoverable(checkUnsafeBuiltins(c.unsafeBuiltinsMap, c.Modules[name])...)
	}
}

func (c *Compiler) checkDeprecatedBuiltins() {
	checkNeeded := false
	for _, b := range c.Required.Builtins {
		if _, found := c.deprecatedBuiltinsMap[b.Name]; found {
			checkNeeded = true
			break
		}
	}
	if !checkNeeded {
		return
	}

	for _, name := range c.sorted {
		if c.strict || c.moduleIsRegoV1Compatible(c.Modules[name]) {
			c.errRecoverable(checkDeprecatedBuiltins(c.deprecatedBuiltinsMap, c.Modules[name])...)
		}
	}
}

func (c *Compiler) compile() {
	plan := c.getOrBuildPlan()

	defer c.sortErrors()
	defer func() {
		if c.localvargen != nil {
			c.localvargen.dedupedRefs = nil
		}
	}()

	if c.metrics != nil {
		for _, s := range plan.stages {
			c.metrics.Timer(s.metricName).Start()
			s.f()
			c.metrics.Timer(s.metricName).Stop()
			if c.unrecoverableErr {
				return
			}
		}
	} else {
		for _, s := range plan.stages {
			s.f()
			if c.unrecoverableErr {
				return
			}
		}
	}
}

// sortErrors orders errors by location so reports read top-to-bottom. The error
// limit marker has no location of its own and is swapped to the end to keep it
// last, wherever it was recorded.
func (c *Compiler) sortErrors() {
	errs := c.Errors
	if i := slices.Index(errs, errLimitReached); i >= 0 {
		errs[i], errs[len(errs)-1] = errs[len(errs)-1], errs[i]
		errs = errs[:len(errs)-1]
	}

	errs.Sort()
}

func (c *Compiler) init() {
	if c.initialized {
		return
	}

	if defaultModuleLoader != nil {
		if c.moduleLoader == nil {
			c.moduleLoader = defaultModuleLoader
		} else {
			first := c.moduleLoader
			c.moduleLoader = func(res map[string]*Module) (map[string]*Module, error) {
				res0, err := first(res)
				if err != nil {
					return nil, err
				}
				res1, err := defaultModuleLoader(res)
				if err != nil {
					return nil, err
				}
				// merge res1 into res0, based on module "file" names, to avoid clashes
				for k, v := range res1 {
					if _, ok := res0[k]; !ok {
						res0[k] = v
					}
				}
				return res0, nil
			}
		}
	}

	// The default built-in function state only fits a compiler that doesn't
	// bring capabilities or built-ins of its own.
	defaults := c.defaultBuiltins
	if c.capabilities != nil || len(c.customBuiltins) > 0 {
		defaults = nil
	}

	if defaults != nil {
		c.capabilities = defaults.capabilities
		c.builtins = defaults.builtins
		c.deprecatedBuiltinsMap = defaults.deprecated
	} else {
		if c.capabilities == nil {
			c.capabilities = CapabilitiesForThisVersion()
		}

		c.builtins = make(map[string]*Builtin, len(c.capabilities.Builtins)+len(c.customBuiltins))
		for _, bi := range c.capabilities.Builtins {
			c.builtins[bi.Name] = bi
			if bi.IsDeprecated() {
				c.deprecatedBuiltinsMap[bi.Name] = struct{}{}
			}
		}

		maps.Copy(c.builtins, c.customBuiltins)
	}

	// Load the global input schema if one was provided.
	if c.schemaSet != nil {
		if schema := c.schemaSet.Get(SchemaRootRef); schema != nil {
			tpe, err := loadSchema(schema, c.capabilities.AllowNet)
			if err != nil {
				if !c.err(newErrorString(TypeErr, nil, err.Error())) {
					return
				}
			} else {
				c.inputType = tpe
			}
		}
	}

	if defaults != nil && c.schemaSet == nil && c.inputType == nil {
		c.TypeEnv = defaults.types.wrap()
	} else {
		c.TypeEnv = newTypeChecker().
			WithSchemaSet(c.schemaSet).
			WithInputType(c.inputType).
			Env(c.builtins)
	}

	// Configure default stage skips based on existing configuration
	if c.evalMode == EvalModeIR {
		c.WithSkipStages(StageBuildRuleIndices, StageBuildComprehensionIndices)
	}
	if c.allowUndefinedFuncCalls {
		c.WithSkipStages(StageCheckUndefinedFuncs, StageCheckSafetyRuleBodies)
	}

	c.initialized = true
}

// err records an error that stops compilation after the current stage.
func (c *Compiler) err(errs ...*Error) bool { // returns if we should continue
	return c.recordErrs(false, errs...)
}

// errRecoverable records an error that lets the remaining stages run, so that one
// compilation can report every violation it finds. Only for checks that leave the
// modules in a state later stages can't produce bogus follow-up errors from.
func (c *Compiler) errRecoverable(errs ...*Error) bool {
	return c.recordErrs(true, errs...)
}

func (c *Compiler) recordErrs(recoverable bool, errs ...*Error) bool {
	if len(errs) == 0 {
		return true
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.maxErrs <= 0 {
		c.Errors = append(c.Errors, errs...)
		c.unrecoverableErr = c.unrecoverableErr || !recoverable
		return true
	}

	remaining := c.maxErrs - int(c.errCount)
	if remaining <= 0 {
		// The error limit has already been reached or exceeded.
		// No more errors should be added.
		return false
	}

	numToTake := min(remaining, len(errs))

	// The limit is reached if, after adding numToTake errors, the total count
	// is equal to c.maxErrs.
	isLimitReachedInThisCall := (int(c.errCount)+numToTake == c.maxErrs)

	c.errCount += uint32(numToTake)
	c.Errors = append(c.Errors, errs[:numToTake]...)
	// Nothing left to collect once the limit is hit, so stop there too.
	c.unrecoverableErr = c.unrecoverableErr || !recoverable || isLimitReachedInThisCall
	if isLimitReachedInThisCall {
		c.Errors = append(c.Errors, errLimitReached)
	}

	return !isLimitReachedInThisCall // Return false if the limit was reached, true otherwise.
}

func (c *Compiler) getExport(pkg Ref) []Ref {
	var refs []Ref
	for _, name := range c.sorted {
		if RefEqual(pkg, c.Modules[name].Package.Path) {
			refs = slices.Grow(refs, len(c.Modules[name].Rules))
			for _, rule := range c.Modules[name].Rules {
				refs = append(refs, rule.Head.Ref().GroundPrefix())
			}
		}
	}
	return refs
}

// getExports groups every module's exported rule refs by package path in one
// pass. Use this instead of getExport per package, which is quadratic.
func (c *Compiler) getExports() *util.HasherMap[Ref, []Ref] {
	rules := util.NewHasherMap[Ref, []Ref](RefEqual)

	for _, name := range c.sorted {
		mod := c.Modules[name]
		refs, _ := rules.Get(mod.Package.Path)
		refs = slices.Grow(refs, len(mod.Rules))
		for _, rule := range mod.Rules {
			refs = append(refs, rule.Head.Ref().GroundPrefix())
		}
		rules.Put(mod.Package.Path, refs)
	}

	// Rules of a package refer to its lazy rule sets by name too.
	for _, set := range c.lazySets {
		pkg := set.Summary.pkg()
		refs, _ := rules.Get(pkg)
		rules.Put(pkg, append(refs, set.Summary.Head.Ref().GroundPrefix()))
	}

	return rules
}

func (c *Compiler) GetAnnotationSet() *AnnotationSet {
	return c.annotationSet
}

func (c *Compiler) checkImports() {
	modules := make([]*Module, 0, len(c.Modules))

	supportsRegoV1Import := c.capabilities.ContainsFeature(FeatureRegoV1Import) ||
		c.capabilities.ContainsFeature(FeatureRegoV1) ||
		c.capabilities.ContainsFeature(FeatureRegoV2)
	supportsRegoV2Import := c.capabilities.ContainsFeature(FeatureRegoV2Import) ||
		c.capabilities.ContainsFeature(FeatureRegoV2)

	for _, name := range c.sorted {
		for _, imp := range c.Modules[name].Imports {
			if !supportsRegoV1Import && RegoV1CompatibleRef.Equal(imp.Path.Value) {
				if !c.errRecoverable(NewError(CompileErr, imp.Loc(), "rego.v1 import is not supported")) {
					continue
				}
			}
			if !supportsRegoV2Import && RegoV2CompatibleRef.Equal(imp.Path.Value) {
				if !c.errRecoverable(NewError(CompileErr, imp.Loc(), "rego.v2 import is not supported")) {
					continue
				}
			}
		}

		if c.strict || c.moduleIsRegoV1Compatible(c.Modules[name]) {
			modules = append(modules, c.Modules[name])
		}
	}

	c.errRecoverable(checkDuplicateImports(modules)...)
}

// checkUnusedImports reports the imports resolveAllRefs found unused. Strict mode
// only, and a stage of its own so these don't cut compilation short.
func (c *Compiler) checkUnusedImports() {
	for _, imp := range c.unusedImports {
		if !c.errRecoverable(NewError(CompileErr, imp.Location, "%s unused", imp.String())) {
			break
		}
	}

	c.unusedImports = nil
}

func (c *Compiler) checkKeywordOverrides() {
	for _, name := range c.sorted {
		if c.strict || c.moduleIsRegoV1Compatible(c.Modules[name]) {
			if !c.errRecoverable(checkRootDocumentOverrides(c.Modules[name])...) {
				continue
			}
		}
	}
}

// moduleRegoVersion returns the rego-version span of mod, falling back to the compiler's default.
func (c *Compiler) moduleRegoVersion(mod *Module) RegoVersionSpan {
	if !mod.regoVersion.IsUndefined() {
		return mod.regoVersion
	}
	if c.defaultRegoVersion == RegoUndefined {
		c.err(NewError(CompileErr, mod.Package.Loc(), "cannot determine rego version for module"))
	}
	return RegoVersionSpanOf(c.defaultRegoVersion)
}

func (c *Compiler) moduleIsRegoV1Compatible(mod *Module) bool {
	return c.moduleRegoVersion(mod).Max().level() >= RegoV1.level()
}

// resolveAllRefs resolves references in expressions to their fully qualified values.
//
// For instance, given the following module:
//
// package a.b
// import data.foo.bar
// p[x] { bar[_] = x }
//
// The reference "bar[_]" would be resolved to "data.foo.bar[_]".
//
// Ref rules are resolved, too:
//
// package a.b
// q { c.d.e == 1 }
// c.d[e] := 1 if e := "e"
//
// The reference "c.d.e" would be resolved to "data.a.b.c.d.e".
func (c *Compiler) resolveAllRefs() {
	exports := c.getExports()
	c.unusedImports = nil

	globals := make(map[Var]*usedRef, 32)

	for _, name := range c.sorted {
		mod := c.Modules[name]
		ruleExports, _ := exports.Get(mod.Package.Path)

		clear(globals)
		storeGlobals(mod.Package, ruleExports, mod.Imports, globals)

		WalkRules(mod, func(rule *Rule) bool {
			err := resolveRefsInRule(globals, rule)
			if err != nil {
				return c.err(newErrorString(CompileErr, rule.Location, err.Error()))
			}
			return false
		})

		if c.strict { // collect unused imports, reported by the CheckUnusedImports stage
			for _, imp := range mod.Imports {
				path := imp.Path.Value.(Ref)
				if FutureRootDocument.Equal(path[0]) || RegoRootDocument.Equal(path[0]) {
					continue // ignore future and rego imports
				}

				for v, u := range globals {
					if v == imp.Name() && !u.used {
						c.unusedImports = append(c.unusedImports, imp)
					}
				}
			}
		}
	}

	if c.moduleLoader != nil {
		parsed, err := c.moduleLoader(c.Modules)
		if err != nil {
			c.err(newErrorString(CompileErr, nil, err.Error()))
			return
		}

		if len(parsed) == 0 {
			return
		}

		for id, module := range parsed {
			c.Modules[id] = module.Copy()
			c.sorted = append(c.sorted, id)
			if c.parsedModules != nil {
				c.parsedModules[id] = module
			}
		}

		slices.Sort(c.sorted)
		c.resolveAllRefs()
	}
}

func (c *Compiler) removeImports() {
	c.imports = make(map[string][]*Import, len(c.Modules))
	for name := range c.Modules {
		c.imports[name], c.Modules[name].Imports = c.Modules[name].Imports, nil
	}
}

func (c *Compiler) initLocalVarGen() {
	c.localvargen = newLocalVarGeneratorForModuleSet(c.sorted, c.Modules)
}

func (c *Compiler) rewriteComprehensionTerms() {
	f := newEqualityFactory(c.localvargen)
	for _, name := range c.sorted {
		// Transform rebuilds what it walks, so finding nothing is not free.
		if !ContainsComprehensions(c.Modules[name]) {
			continue
		}
		_, _ = rewriteComprehensionTerms(f, c.Modules[name]) // ignore error
	}
}

func containsWith(x any) bool {
	found := false
	WalkWiths(x, func(*With) bool {
		found = true
		return found
	})
	return found
}

func (c *Compiler) rewriteExprTerms() {
	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {
			rewriteExprTermsInHead(c.localvargen, rule)
			rule.Body = rewriteExprTermsInBody(c.localvargen, rule.Body)
			return false
		})
	}
}

func (c *Compiler) rewriteRuleHeadRefs() {
	f := newEqualityFactory(c.localvargen)
	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {

			ref := rule.Head.Ref()
			// NOTE(sr): We're backfilling Refs here -- all parser code paths would have them, but
			//           it's possible to construct Module{} instances from Golang code, so we need
			//           to accommodate for that, too.
			if len(rule.Head.Reference) == 0 {
				rule.Head.Reference = ref
			}

			cannotSpeakStringPrefixRefs := true
			cannotSpeakGeneralRefs := true
			for _, f := range c.capabilities.Features {
				switch f {
				case FeatureRefHeadStringPrefixes:
					cannotSpeakStringPrefixRefs = false
				case FeatureRefHeads:
					cannotSpeakGeneralRefs = false
				case FeatureRegoV1, FeatureRegoV2:
					cannotSpeakStringPrefixRefs = false
					cannotSpeakGeneralRefs = false
				}
			}

			if cannotSpeakStringPrefixRefs && cannotSpeakGeneralRefs && rule.Head.Name == "" {
				c.err(NewError(CompileErr, rule.Loc(), "rule heads with refs are not supported: %v", rule.Head.Reference))
				return true
			}

			// Calls resolve a function by its exact ref, so a non-scalar term in it
			// (composites are rewritten into vars below) leaves the function uncallable.
			if len(rule.Head.Args) > 0 {
				for _, term := range ref[1:] {
					if !IsScalar(term.Value) {
						loc := term.Location
						if loc == nil {
							loc = rule.Loc()
						}
						c.err(NewError(TypeErr, loc, "functions cannot have variables, references, or composite values in their rule ref: %v", rule.Head.Reference))
						return true
					}
				}
			}

			for i := 1; i < len(ref); i++ {
				if cannotSpeakGeneralRefs && (rule.Head.RuleKind() == MultiValue || i != len(ref)-1) { // last
					if _, ok := ref[i].Value.(String); !ok {
						if !c.err(NewError(TypeErr, rule.Loc(), "rule heads with general refs (containing variables) are not supported: %v", rule.Head.Reference)) {
							return true
						}
						continue
					}
				}

				// Rewrite so that any non-scalar elements in the rule's ref are vars:
				//     p.q.r[y.z] { ... }  =>  p.q.r[__local0__] { __local0__ = y.z }
				//     p.q[a.b][c.d] { ... }  =>  p.q[__local0__] { __local0__ = a.b; __local1__ = c.d }
				// because that's what the RuleTree knows how to deal with.
				if _, ok := ref[i].Value.(Var); !ok && !IsScalar(ref[i].Value) {
					expr := f.Generate(ref[i])
					c.localvargen.recordSubject(expr.Operand(0).Value.(Var), ref[i])
					if i == len(ref)-1 && rule.Head.Key.Equal(ref[i]) {
						rule.Head.Key = expr.Operand(0)
					}
					rule.Head.Reference[i] = expr.Operand(0)
					rule.Body = appendToBody(rule.Body, expr)
				}
			}

			return true
		})
	}
}

// checkVoidCalls errors are not recoverable: the type checker has no type for an
// expression using a void result, and reports a bogus "undefined function" for it.
func (c *Compiler) checkVoidCalls() {
	for _, name := range c.sorted {
		c.err(checkVoidCalls(c.TypeEnv, c.Modules[name])...)
	}
}

func (c *Compiler) builtinLoc(ref Ref) *Builtin {
	n := ref.String()
	if b, ok := c.builtins[n]; ok {
		return b
	}
	if b, ok := c.customBuiltins[n]; ok {
		return b
	}
	return nil
}

// isRefToKnownDefinedRule answers whether a rule (counting all incremental definitions) reference
// is known to evaluate to a value (not undefined). A rule reference is considered safe if it references
// a rule with no arguments (i.e. not a function) and:
// - The rule has a `default` value assigned
// - The rule is a multi-value rule — it generates a set that may be empty but not undefined
// - The rule is a "constant", meaning it has a single definition, a ground value and no body
func (c *Compiler) isRefToKnownDefinedRule(ref Ref) bool {
	var matched *TreeNode
	if len(ref) < 2 || !ref.HasPrefix(DefaultRootRef) {
		return false
	}
	if matched = c.RuleTree.Find(ref); matched == nil || len(matched.Values) == 0 {
		return false
	}
	first := matched.Values[0]
	if len(first.Head.Args) > 0 {
		return false
	}
	if first.Default || first.Head.RuleKind() == MultiValue {
		return true
	}
	if len(matched.Values) == 1 {
		return isConstantRule(first)
	}
	return slices.ContainsFunc(matched.Values[1:], func(r *Rule) bool {
		return r.Default
	})
}

// templateStringRewriter
type templateStringRewriter struct {
	rule        *Rule
	gen         *localVarGenerator
	vis         *VarVisitor
	rewritten   map[Var]Var
	arity       func(Ref) int
	safeRuleRef func(Ref) bool
	builtins    builtinLocator
	capsSupport bool
}

func rewriterFromCompiler(c *Compiler) *templateStringRewriter {
	return &templateStringRewriter{
		vis:         NewVarVisitor(),
		gen:         c.localvargen,
		builtins:    c.builtinLoc,
		arity:       c.GetArity,
		safeRuleRef: c.isRefToKnownDefinedRule,
		rewritten:   c.RewrittenVars,
		capsSupport: c.supportsTemplateStrings(c.defaultRegoVersion),
	}
}

func (c *Compiler) supportsTemplateStrings(v RegoVersion) bool {
	return c.capabilities.ContainsFeatureAt(FeatureTemplateStrings, v) &&
		c.capabilities.ContainsBuiltin(InternalTemplateString.Name)
}

func rewriterFromQueryCompiler(qc *queryCompiler, gen *localVarGenerator) *templateStringRewriter {
	rw := rewriterFromCompiler(qc.compiler)
	rw.gen = gen
	return rw
}

func (tsr *templateStringRewriter) Clear() *templateStringRewriter {
	tsr.rule = nil
	tsr.vis = tsr.vis.Clear()
	return tsr
}

// rewriteTemplateStrings rewrites template-string calls as they appear in bodies; e.g. rules, comprehensions, etc.
func (c *Compiler) rewriteTemplateStrings() {
	tsr := rewriterFromCompiler(c)
	modified := false
	for _, name := range c.sorted {
		mod := c.Modules[name]
		tsr.capsSupport = c.supportsTemplateStrings(c.moduleRegoVersion(mod).Min())
		WalkRules(mod, func(r *Rule) bool {
			// The output vars computed below are read only to resolve a template
			// string, and most rules have none to resolve.
			if !containsTemplateString(r) {
				return false
			}

			tsr = tsr.Clear()
			safe := r.Head.Args.Vars()

			if len(r.Head.Args) > 0 {
				tsr.vis = tsr.vis.WithParams(VarVisitorParams{SkipTemplateStrings: true})
				tsr.vis.WalkArgs(r.Head.Args)
			}

			safe.Update(ReservedVars)

			modrec, safe, errs := rewriteTemplateStrings(tsr, safe, r.Body)
			if modrec {
				modified = true
			}
			c.err(errs...)

			if modrec, _, errs = rewriteTemplateStrings(tsr, safe, r.Head); modrec {
				modified = true
			}
			c.err(errs...)

			return false
		})
	}
	if modified {
		c.Required.addBuiltinSorted(InternalTemplateString)
	}
}

func containsTemplateString(x any) bool {
	found := false
	WalkTerms(x, func(t *Term) bool {
		if _, ok := t.Value.(*TemplateString); ok {
			found = true
		}
		return found
	})
	return found
}

func rewriteTemplateStrings(tsr *templateStringRewriter, globals VarSet, x any) (bool, VarSet, Errors) {
	var errs Errors
	var modified bool

	// All output vars in the current body are safe, recursively
	var safe VarSet
	if b, ok := x.(Body); ok {
		safe = outputVarsForBody(b, tsr.arity, globals, tsr.vis)
		safe.Update(globals)
	} else {
		safe = globals.Copy()
	}

	vis := NewGenericVisitor(func(x any) bool {
		var modrec bool
		var errsrec Errors
		switch x := x.(type) {
		case *Term:
			if _, ok := x.Value.(*TemplateString); ok {
				modrec, errsrec = rewriteTemplateStringTerm(tsr, safe, x)
			}
		case *SetComprehension:
			var s VarSet
			modrec, s, errsrec = rewriteTemplateStrings(tsr, safe, x.Body)
			if modrec {
				modified = true
			}
			errs = append(errs, errsrec...)

			modrec, errsrec = rewriteTemplateStringTerm(tsr, s, x.Term)
		case *ArrayComprehension:
			var s VarSet
			modrec, s, errsrec = rewriteTemplateStrings(tsr, safe, x.Body)
			if modrec {
				modified = true
			}
			errs = append(errs, errsrec...)

			modrec, errsrec = rewriteTemplateStringTerm(tsr, s, x.Term)
		case *ObjectComprehension:
			var s VarSet
			modrec, s, errsrec = rewriteTemplateStrings(tsr, safe, x.Body)
			if modrec {
				modified = true
			}
			errs = append(errs, errsrec...)

			modrec, errsrec = rewriteTemplateStringTerm(tsr, s, x.Key)
			if modrec {
				modified = true
			}
			errs = append(errs, errsrec...)

			modrec, errsrec = rewriteTemplateStringTerm(tsr, s, x.Value)
		case *Every:
			modrec, errsrec = rewriteTemplateStringTerm(tsr, safe, x.Domain)
			if modrec {
				modified = true
			}
			errs = append(errs, errsrec...)

			s := safe.Copy()
			s.Update(x.KeyValueVars())
			modrec, _, errsrec = rewriteTemplateStrings(tsr, s, x.Body)
		}
		if modrec {
			modified = true
		}
		errs = append(errs, errsrec...)
		return false
	})
	vis.Walk(x)

	return modified, safe, errs
}

func rewriteTemplateStringTerm(tsr *templateStringRewriter, globals VarSet, t *Term) (bool, Errors) {
	if ts, ok := t.Value.(*TemplateString); ok {
		call, errs := rewriteTemplateString(tsr, globals, t.Loc(), ts)
		if len(errs) != 0 {
			return false, errs
		}
		t.Value = call
		return true, nil
	}
	return false, nil
}

type builtinLocator func(Ref) *Builtin

// templateStringExprName names a non-term expression found in a template-string,
// using the Rego keyword for the logical operators that can reach the compiler.
func templateStringExprName(terms any) string {
	switch terms.(type) {
	case *LogicalOr:
		return "or"
	case *LogicalAnd:
		return "and"
	}
	return TypeName(terms)
}

func rewriteTemplateString(tsr *templateStringRewriter, safe VarSet, loc *Location, ts *TemplateString) (Call, Errors) {
	if !tsr.capsSupport {
		return nil, Errors{NewError(CompileErr, loc, "template-strings are not supported")}
	}

	var errs Errors
	terms := make([]*Term, 0, len(ts.Parts))

	if len(ts.Parts) == 0 {
		terms = append(terms, NewTerm(InternedEmptyStringValue).SetLocation(loc))
	} else {
		// Note: we don't care about not exprs here
		vis := ClearOrNewVarVisitor(nil).WithParams(SafetyCheckVisitorParams)
		for _, p := range ts.Parts {
			switch p := p.(type) {
			case *Expr:
				var t *Term
				if p.IsCall() {
					// Assert that the call isn't for a known relation built-in
					if bi := tsr.builtins(p.Operator()); bi != nil && bi.Relation {
						errs = append(errs, NewError(
							CompileErr,
							t.Loc(),
							"illegal call to relation built-in '%s' that may cause multiple outputs", bi.Name,
						))
						continue
					}
					t = CallTerm(p.Terms.([]*Term)...)
				} else {
					var ok bool
					t, ok = p.Terms.(*Term)
					if !ok {
						errs = append(errs, NewError(
							CompileErr,
							p.Location,
							"unexpected '%s' in template-string expression", templateStringExprName(p.Terms)))
						continue
					}
				}

				if ref, ok := t.Value.(Ref); ok && tsr.safeRuleRef(ref) {
					terms = append(terms, SetTerm(t))
					continue
				}

				if _, ok := t.Value.(Var); ok {
					terms = append(terms, SetTerm(t))
					continue
				}

				// Note: we don't care about not exprs here
				vis = ClearOrNewVarVisitor(vis).WithParams(SafetyCheckVisitorParams)
				vis.Walk(t)
				vars := vis.Vars()
				if vars.DiffCount(safe) > 0 {
					unsafe := vars.Diff(safe)
					for _, v := range unsafe.Sorted() {
						if w, ok := tsr.rewritten[v]; ok {
							v = w
						}
						errs = append(errs, NewError(CompileErr, t.Loc(), "var %v is undeclared", v))
					}
				}

				loc := t.Loc()
				x := NewTerm(tsr.gen.Generate()).SetLocation(loc)
				capture := Equality.Expr(x, t).SetLocation(loc)
				capture.With = p.With
				terms = append(terms, SetComprehensionTerm(x, NewBody(capture)).SetLocation(loc))
			case *Term:
				terms = append(terms, p)
			default:
				errs = append(errs, NewError(
					CompileErr,
					loc,
					"expected only term or expression parts in template-string, got %T", p,
				))
				return nil, errs
			}
		}
	}

	call := InternalTemplateString.Call(ArrayTerm(terms...)).Value.(Call)
	return call, errs
}

func (c *Compiler) rewritePrintCalls() {
	var modified bool
	if !c.enablePrintStatements {
		for _, name := range c.sorted {
			if erasePrintCalls(c.Modules[name]) {
				modified = true
			}
		}
	} else {
		vis := varVisitorPool.Get()

		for _, name := range c.sorted {
			WalkRules(c.Modules[name], func(r *Rule) bool {
				vis = vis.Clear()
				vis.vars.Update(ReservedVars)
				if len(r.Head.Args) > 0 {
					vis.WithParams(VarVisitorParams{SkipWildcardVars: true}).WalkArgs(r.Head.Args)
				}

				bodyVis := func(b Body) bool {
					modrec, errs := rewritePrintCalls(c.localvargen, c.GetArity, vis.vars, c.RewrittenVars, b)
					if modrec {
						modified = true
					}
					if len(errs) > 0 {
						c.err(errs...)
						return true
					}
					return false
				}
				WalkBodies(r.Head, bodyVis)
				if !bodyVis(r.Body) {
					for _, expr := range r.Body {
						WalkBodies(expr, bodyVis)
					}
				}

				return false
			})
		}

		varVisitorPool.Put(vis)
	}
	if modified {
		c.Required.addBuiltinSorted(Print)
	}
}

// checkVoidCalls returns errors for any expressions that treat void function
// calls as values. The only void functions in Rego are specific built-ins like
// print().
func checkVoidCalls(env *TypeEnv, x any) Errors {
	var errs Errors
	WalkTerms(x, func(x *Term) bool {
		if call, ok := x.Value.(Call); ok {
			if tpe, ok := env.GetByValue(call[0].Value).(*types.Function); ok && tpe.Result() == nil {
				errs = append(errs, NewError(TypeErr, x.Loc(), "%v used as value", call))
			}
		}
		return false
	})
	return errs
}

// rewritePrintCalls will rewrite the body so that print operands are captured
// in local variables and their evaluation occurs within a comprehension.
// Wrapping the terms inside of a comprehension ensures that undefined values do
// not short-circuit evaluation.
//
// For example, given the following print statement:
//
//	print("the value of x is:", input.x)
//
// The expression would be rewritten to:
//
//	print({__local0__ | __local0__ = "the value of x is:"}, {__local1__ | __local1__ = input.x})
func rewritePrintCalls(gen *localVarGenerator, getArity func(Ref) int, globals VarSet, rewritten map[Var]Var, body Body) (bool, Errors) {
	var errs Errors
	var modified bool

	// Visit nested bodies recursively to ensure print statements inside those
	// bodies only close over variables that are safe.
	for i := range body {
		if containsNestedBody(body[i]) {
			safe := outputVarsForBody(body[:i], getArity, globals, nil)
			safe.Update(globals)
			WalkClosures(body[i], func(x any) bool {
				var modrec bool
				var errsrec Errors
				switch x := x.(type) {
				case *SetComprehension:
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Body)
				case *ArrayComprehension:
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Body)
				case *ObjectComprehension:
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Body)
				case *Every:
					safe.Update(x.KeyValueVars())
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Body)
				case *Not:
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Body)
				case *LogicalAnd:
					var modR bool
					var errsR Errors
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Lhs)
					modR, errsR = rewritePrintCalls(gen, getArity, safe, rewritten, x.Rhs)
					modrec = modrec || modR
					errsrec = append(errsrec, errsR...)
				case *LogicalOr:
					var modR bool
					var errsR Errors
					modrec, errsrec = rewritePrintCalls(gen, getArity, safe, rewritten, x.Lhs)
					modR, errsR = rewritePrintCalls(gen, getArity, safe, rewritten, x.Rhs)
					modrec = modrec || modR
					errsrec = append(errsrec, errsR...)
				}
				if modrec {
					modified = true
				}
				errs = append(errs, errsrec...)
				return true
			})
			if len(errs) > 0 {
				return false, errs
			}
		}
	}

	vis := varVisitorPool.Get()
	defer varVisitorPool.Put(vis)

	for i := range body {
		if !isPrintCall(body[i]) {
			continue
		}

		modified = true

		var errs Errors
		safe := outputVarsForBody(body[:i], getArity, globals, nil)
		safe.Update(globals)

		// Fixes Issue #7647 by adding generated variables to the safe set
		WalkVars(body[:i], func(v Var) bool {
			if v.IsGenerated() {
				safe.Add(v)
			}
			return false
		})

		args := body[i].Operands()

		for j := range args {
			// Note: we don't care about not exprs here
			vis = vis.Clear().WithParams(SafetyCheckVisitorParams)
			vis.Walk(args[j])
			vars := vis.Vars()
			if vars.DiffCount(safe) > 0 {
				unsafe := vars.Diff(safe)
				for _, v := range unsafe.Sorted() {
					if w, ok := rewritten[v]; ok {
						v = w
					}
					errs = append(errs, NewError(CompileErr, args[j].Loc(), "var %v is undeclared", v))
				}
			}
		}

		if len(errs) > 0 {
			return false, errs
		}

		terms := make([]*Term, 0, len(args))

		for j := range args {
			x := NewTerm(gen.Generate()).SetLocation(args[j].Loc())
			capture := Equality.Expr(x, args[j]).SetLocation(args[j].Loc())
			terms = append(terms, SetComprehensionTerm(x, NewBody(capture)).SetLocation(args[j].Loc()))
		}

		body.Set(NewExpr([]*Term{
			NewTerm(InternalPrint.Ref()).SetLocation(body[i].Loc()),
			ArrayTerm(terms...).SetLocation(body[i].Loc()),
		}).SetLocation(body[i].Loc()), i)
	}

	return modified, nil
}

// containsNestedBody returns true if x contains any node that carries a nested
// body which rewritePrintCalls needs to descend into. This is a superset of
// ContainsClosures, which ignores not/and/or expressions.
func containsNestedBody(x any) bool {
	found := false
	WalkClosures(x, func(any) bool {
		found = true
		return found
	})
	return found
}

func erasePrintCalls(node any) bool {
	var modified bool
	vis := NewGenericVisitor(func(x any) bool {
		var modrec bool
		switch x := x.(type) {
		case *Rule:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *ArrayComprehension:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *SetComprehension:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *ObjectComprehension:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *Every:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *Not:
			modrec, x.Body = erasePrintCallsInBody(x.Body)
		case *LogicalAnd:
			modL, lhs := erasePrintCallsInBody(x.Lhs)
			modR, rhs := erasePrintCallsInBody(x.Rhs)
			x.Lhs, x.Rhs = lhs, rhs
			modrec = modL || modR
		case *LogicalOr:
			modL, lhs := erasePrintCallsInBody(x.Lhs)
			modR, rhs := erasePrintCallsInBody(x.Rhs)
			x.Lhs, x.Rhs = lhs, rhs
			modrec = modL || modR
		}
		if modrec {
			modified = true
		}
		return false
	})
	vis.Walk(node)
	return modified
}

func erasePrintCallsInBody(x Body) (bool, Body) {

	if !containsPrintCall(x) {
		return false, x
	}

	var cpy Body

	for i := range x {

		// Recursively visit any comprehensions contained in this expression.
		erasePrintCalls(x[i])

		if !isPrintCall(x[i]) {
			cpy.Append(x[i])
		}
	}

	if len(cpy) == 0 {
		term := BooleanTerm(true).SetLocation(x.Loc())
		expr := NewExpr(term).SetLocation(x.Loc())
		cpy.Append(expr)
	}

	return true, cpy
}

func containsPrintCall(x any) bool {
	var found bool
	WalkExprs(x, func(expr *Expr) bool {
		if !found {
			if isPrintCall(expr) {
				found = true
			}
		}
		return found
	})
	return found
}

func isPrintCall(x *Expr) bool {
	return x.IsCall() && x.Operator().Equal(Interned.Refs.Print)
}

// rewriteRefsInHead will rewrite rules so that the head does not contain any
// terms that require evaluation (e.g., refs or comprehensions). If the key or
// value contains one or more of these terms, the key or value will be moved
// into the body and assigned to a new variable. The new variable will replace
// the key or value in the head.
//
// For instance, given the following rule:
//
// p[{"foo": data.foo[i]}] { i < 100 }
//
// The rule would be re-written as:
//
// p[__local0__] { i < 100; __local0__ = {"foo": data.foo[i]} }
func (c *Compiler) rewriteRefsInHead() {
	f := newEqualityFactory(c.localvargen)
	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {
			if requiresEval(rule.Head.Key) {
				expr := f.Generate(rule.Head.Key)
				rule.Head.Key = expr.Operand(0)
				rule.Body = appendToBody(rule.Body, expr)
			}
			if requiresEval(rule.Head.Value) {
				expr := f.Generate(rule.Head.Value)
				rule.Head.Value = expr.Operand(0)
				rule.Body = appendToBody(rule.Body, expr)
			}
			for i := 0; i < len(rule.Head.Args); i++ {
				if requiresEval(rule.Head.Args[i]) {
					expr := f.Generate(rule.Head.Args[i])
					rule.Head.Args[i] = expr.Operand(0)
					rule.Body = appendToBody(rule.Body, expr)
				}
			}
			return false
		})
	}
}

func (c *Compiler) rewriteEquals() {
	modified := false
	for _, name := range c.sorted {
		modified = rewriteEquals(c.Modules[name]) || modified
	}
	if modified {
		c.Required.addBuiltinSorted(Equal)
	}
}

// rewriteLogicalAnd flattens `and` expressions that are semantically
// equivalent to sequential expressions in the enclosing body.
func (c *Compiler) rewriteLogicalAnd() {
	for _, name := range c.sorted {
		mod := c.Modules[name]
		for _, rule := range mod.Rules {
			WalkRules(rule, func(r *Rule) bool {
				safe := ReservedVars.Copy()
				if len(r.Head.Args) > 0 {
					vis := varVisitorPool.Get()
					vis.Clear().WithParams(VarVisitorParams{SkipWildcardVars: true}).WalkArgs(r.Head.Args)
					safe.Update(vis.vars)
					varVisitorPool.Put(vis)
				}
				r.Body = flattenLogicalAndBody(r.Body, safe, c.builtins, c.GetArity)
				flattenLogicalAndInNode(r.Head.Key, safe, c.builtins, c.GetArity)
				flattenLogicalAndInNode(r.Head.Value, safe, c.builtins, c.GetArity)
				return false
			})
		}
	}
}

func flattenLogicalAndInNode(node any, safe VarSet, builtins map[string]*Builtin, arity func(Ref) int) {
	if node == nil {
		return
	}
	if t, ok := node.(*Term); ok && t == nil {
		return
	}
	NewGenericVisitor(func(x any) bool {
		switch x := x.(type) {
		case *ArrayComprehension:
			compSafe := safe.Copy()
			x.Body = flattenLogicalAndBody(x.Body, compSafe, builtins, arity)
			flattenLogicalAndInNode(x.Term, compSafe, builtins, arity)
			return true
		case *SetComprehension:
			compSafe := safe.Copy()
			x.Body = flattenLogicalAndBody(x.Body, compSafe, builtins, arity)
			flattenLogicalAndInNode(x.Term, compSafe, builtins, arity)
			return true
		case *ObjectComprehension:
			compSafe := safe.Copy()
			x.Body = flattenLogicalAndBody(x.Body, compSafe, builtins, arity)
			flattenLogicalAndInNode(x.Key, compSafe, builtins, arity)
			flattenLogicalAndInNode(x.Value, compSafe, builtins, arity)
			return true
		}
		return false
	}).Walk(node)
}

func flattenLogicalAndBody(body Body, safe VarSet, builtins map[string]*Builtin, arity func(Ref) int) Body {
	if len(body) == 0 {
		return body
	}

	vis := varVisitorPool.Get()
	defer varVisitorPool.Put(vis)
	output := NewVarSet()

	var result Body
	for i, expr := range body {
		switch t := expr.Terms.(type) {
		case *Every:
			flattenLogicalAndInNode(t.Domain, safe, builtins, arity)
			evSafe := safe.Copy()
			evSafe.Update(t.KeyValueVars())
			t.Body = flattenLogicalAndBody(t.Body, evSafe, builtins, arity)
		case *Not:
			t.Body = flattenLogicalAndBody(t.Body, safe.Copy(), builtins, arity)
		case *LogicalOr:
			t.Lhs = flattenLogicalAndBody(t.Lhs, safe.Copy(), builtins, arity)
			t.Rhs = flattenLogicalAndBody(t.Rhs, safe.Copy(), builtins, arity)
		case *LogicalAnd:
			t.Lhs = flattenLogicalAndBody(t.Lhs, safe.Copy(), builtins, arity)
			t.Rhs = flattenLogicalAndBody(t.Rhs, safe.Copy(), builtins, arity)
		default:
			switch ts := expr.Terms.(type) {
			case *Term:
				flattenLogicalAndInNode(ts, safe, builtins, arity)
			case []*Term:
				for _, t := range ts {
					flattenLogicalAndInNode(t, safe, builtins, arity)
				}
			}
		}
		for _, w := range expr.With {
			flattenLogicalAndInNode(w.Value, safe, builtins, arity)
		}

		if a, ok := expr.Terms.(*LogicalAnd); ok && canFlattenLogicalAnd(expr, a, safe, builtins, arity, vis) {
			if result == nil {
				result = make(Body, 0, len(body)+len(a.Lhs)+len(a.Rhs)-1)
				for _, prev := range body[:i] {
					result.Append(prev)
				}
			}
			for _, e := range a.Lhs {
				result.Append(e)
			}
			for _, e := range a.Rhs {
				result.Append(e)
			}
		} else if result != nil {
			result.Append(expr)
		}

		clear(output)
		safe.Update(outputVarsForExpr(expr, arity, safe, output, vis))
	}

	if result != nil {
		return result
	}
	return body
}

func canFlattenLogicalAnd(expr *Expr, a *LogicalAnd, safe VarSet, builtins map[string]*Builtin, arity func(Ref) int, vis *VarVisitor) bool {
	if expr.Negated || len(expr.With) > 0 {
		return false
	}
	if a.ExplicitLhs || a.ExplicitRhs {
		return false
	}
	return isSingleResultClosedOperand(a.Lhs, safe, builtins, arity, vis) &&
		isSingleResultClosedOperand(a.Rhs, safe, builtins, arity, vis)
}

func isSingleResultClosedOperand(body Body, safe VarSet, builtins map[string]*Builtin, arity func(Ref) int, vis *VarVisitor) bool {
	params := VarVisitorParams{
		SkipRefCallHead: true,
		SkipClosures:    true,
		SkipWithTarget:  true,
	}
	var localSafe VarSet
	hasSafe := func(v Var) bool {
		return safe.Contains(v) || (localSafe != nil && localSafe.Contains(v))
	}
	for _, e := range body {
		if e.IsAssignment() {
			return false
		}
		switch t := e.Terms.(type) {
		case *SomeDecl:
			return false
		case *Not, *LogicalOr, *LogicalAnd:
			for _, w := range e.With {
				vis.Clear().WithParams(params).Walk(w.Value)
				for v := range vis.vars {
					if !hasSafe(v) {
						return false
					}
				}
			}
		case *Every:
			vis.Clear().WithParams(params).Walk(t.Domain)
			for v := range vis.vars {
				if !hasSafe(v) {
					return false
				}
			}
			for _, w := range e.With {
				vis.Clear().WithParams(params).Walk(w.Value)
				for v := range vis.vars {
					if !hasSafe(v) {
						return false
					}
				}
			}
		default:
			if hasRelationBuiltinCall(e, builtins) {
				return false
			}
			// Allow compiler-generated temporary output vars (e.g. from
			// rewriteExprTerms hoisting a nested call like count(input.y) == 3)
			// provided all inputs are already safe and the call is single-output.
			var outVar Var
			if e.IsCall() {
				ops := e.Operands()
				if n := arity(e.Operator()); n >= 0 && len(ops) == n+1 {
					if v, ok := ops[n].Value.(Var); ok && v.IsGenerated() && !v.IsWildcard() {
						outVar = v
					}
				}
			}
			vis.Clear().WithParams(params).Walk(e)
			for v := range vis.vars {
				if !hasSafe(v) && v != outVar {
					return false
				}
			}
			if outVar != "" {
				if localSafe == nil {
					localSafe = NewVarSet()
				}
				localSafe.Add(outVar)
			}
		}
	}
	return true
}

func hasRelationBuiltinCall(expr *Expr, builtins map[string]*Builtin) bool {
	if expr.IsCall() {
		if bi := builtins[expr.Operator().String()]; bi != nil && bi.Relation {
			return true
		}
	}
	found := false
	vis := NewGenericVisitor(func(x any) bool {
		switch x := x.(type) {
		case *ArrayComprehension, *SetComprehension, *ObjectComprehension, *Every, *Not, *LogicalAnd, *LogicalOr:
			return true
		case Call:
			if len(x) > 0 {
				if bi := builtins[x[0].String()]; bi != nil && bi.Relation {
					found = true
					return true
				}
			}
		}
		return found
	})
	switch ts := expr.Terms.(type) {
	case *Term:
		vis.Walk(ts)
	case []*Term:
		for _, t := range ts {
			vis.Walk(t)
			if found {
				return true
			}
		}
	}
	return found
}

func (c *Compiler) rewriteDynamicTerms() {
	f := newEqualityFactory(c.localvargen)
	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {
			rule.Body = rewriteDynamics(f, rule.Body)
			return false
		})
	}
}

// rewriteTestRuleEqualities rewrites equality expressions in test rule bodies to create local vars for statements that would otherwise
// not have their values captured through tracing, such as refs and comprehensions not unified/assigned to a local var.
// For example, given the following module:
//
//	package test
//
//	p.q contains v if {
//		some v in numbers.range(1, 3)
//	}
//
//	p.r := "foo"
//
//	test_rule {
//		p == {
//			"q": {4, 5, 6}
//		}
//	}
//
// `p` in `test_rule` resolves to `data.test.p`, which won't be an entry in the virtual-cache and must therefore be calculated after-the-fact.
// If `p` isn't captured in a local var, there is no trivial way to retrieve its value for test reporting.
func (c *Compiler) rewriteTestRuleEqualities() {
	if !c.rewriteTestRulesForTracing {
		return
	}

	f := newEqualityFactory(c.localvargen)
	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {
			if strings.HasPrefix(string(rule.Head.Name), "test_") {
				rule.Body = rewriteTestEqualities(f, rule.Body)
			}
			return false
		})
	}
}

func (c *Compiler) parseMetadataBlocks() {
	// Only parse annotations if rego.metadata built-ins are called
	regoMetadataCalled := false
	for _, name := range c.sorted {
		WalkExprs(c.Modules[name], func(expr *Expr) bool {
			if isRegoMetadataCall(expr) {
				regoMetadataCalled = true
			}
			return regoMetadataCalled
		})

		if regoMetadataCalled {
			break
		}
	}

	if regoMetadataCalled {
		// NOTE: Possible optimization: only parse annotations for modules on the path of rego.metadata-calling module
		for _, name := range c.sorted {
			mod := c.Modules[name]
			if len(mod.Annotations) == 0 {
				if mod.unparsed == nil { // rows still known
					recordMetadata(mod)
				}
				var errs Errors
				mod.Annotations, errs = parseMetadataBlocks(len(mod.unparsed), slices.Values(mod.unparsed))
				if !c.err(errs...) || !c.err(checkAnnotationScopes(mod)...) {
					return
				}

				attachRuleAnnotations(mod)
			}
		}
	}
}

func (c *Compiler) rewriteRegoMetadataCalls() {
	eqFactory := newEqualityFactory(c.localvargen)

	_, chainFuncAllowed := c.builtins[RegoMetadataChain.Name]
	_, ruleFuncAllowed := c.builtins[RegoMetadataRule.Name]

	for _, name := range c.sorted {
		WalkRules(c.Modules[name], func(rule *Rule) bool {
			var firstChainCall, firstRuleCall *Expr

			WalkExprs(rule, func(expr *Expr) bool {
				if chainFuncAllowed && firstChainCall == nil && isRegoMetadataChainCall(expr) {
					firstChainCall = expr
				} else if ruleFuncAllowed && firstRuleCall == nil && isRegoMetadataRuleCall(expr) {
					firstRuleCall = expr
				}
				return firstChainCall != nil && firstRuleCall != nil
			})

			chainCalled := firstChainCall != nil
			ruleCalled := firstRuleCall != nil

			if chainCalled || ruleCalled {
				body := make(Body, 0, len(rule.Body)+2)

				var metadataChainVar Var
				if chainCalled {
					// Create and inject metadata chain for rule
					chain, err := createMetadataChain(c.annotationSet.Chain(rule))
					if err != nil {
						return !c.err(err)
					}

					chain.Location = firstChainCall.Location
					eq := eqFactory.Generate(chain)
					metadataChainVar = eq.Operands()[0].Value.(Var)
					body = appendToBody(body, eq)
				}

				var metadataRuleVar Var
				if ruleCalled {
					// Create and inject metadata for rule
					var metadataRuleTerm *Term

					a := getPrimaryRuleAnnotations(c.annotationSet, rule)
					if a != nil {
						annotObj, err := a.toTerm()
						if err != nil {
							return !c.err(err)
						}
						metadataRuleTerm = annotObj
					} else {
						// If rule has no annotations, assign an empty object
						metadataRuleTerm = NewTerm(InternedEmptyObjectValue)
					}

					metadataRuleTerm.Location = firstRuleCall.Location
					eq := eqFactory.Generate(metadataRuleTerm)
					metadataRuleVar = eq.Operands()[0].Value.(Var)
					body = appendToBody(body, eq)
				}

				body = appendToBody(body, rule.Body...)
				rule.Body = body

				vis := func(b Body) bool {
					return !c.err(rewriteRegoMetadataCalls(&metadataChainVar, &metadataRuleVar, b, &c.RewrittenVars)...)
				}
				WalkBodies(rule.Head, vis)
				if !vis(rule.Body) {
					for _, expr := range rule.Body {
						WalkBodies(expr, vis)
					}
				}
			}

			return false
		})
	}
}

func getPrimaryRuleAnnotations(as *AnnotationSet, rule *Rule) *Annotations {
	annots := as.GetRuleScope(rule)
	if len(annots) == 0 {
		return nil
	}

	// chain must start with annotations declared closest to rule, then going outward
	return slices.MinFunc(annots, func(a, b *Annotations) int {
		return a.Location.Compare(b.Location)
	})
}

func rewriteRegoMetadataCalls(metadataChainVar *Var, metadataRuleVar *Var, body Body, rewrittenVars *map[Var]Var) Errors {
	var errs Errors

	WalkClosures(body, func(x any) bool {
		switch x := x.(type) {
		case *ArrayComprehension:
			errs = rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Body, rewrittenVars)
		case *SetComprehension:
			errs = rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Body, rewrittenVars)
		case *ObjectComprehension:
			errs = rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Body, rewrittenVars)
		case *Every:
			errs = rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Body, rewrittenVars)
		case *Not:
			errs = rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Body, rewrittenVars)
		case *LogicalAnd:
			errs = append(errs, rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Lhs, rewrittenVars)...)
			errs = append(errs, rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Rhs, rewrittenVars)...)
		case *LogicalOr:
			errs = append(errs, rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Lhs, rewrittenVars)...)
			errs = append(errs, rewriteRegoMetadataCalls(metadataChainVar, metadataRuleVar, x.Rhs, rewrittenVars)...)
		}
		return true
	})

	for i := range body {
		expr := body[i]
		var metadataVar Var

		if metadataChainVar != nil && isRegoMetadataChainCall(expr) {
			metadataVar = *metadataChainVar
		} else if metadataRuleVar != nil && isRegoMetadataRuleCall(expr) {
			metadataVar = *metadataRuleVar
		} else {
			continue
		}

		// NOTE(johanfylling): An alternative strategy would be to walk the body and replace all operands[0]
		// usages with *metadataChainVar
		operands := expr.Operands()
		var newExpr *Expr
		if len(operands) > 0 { // There is an output var to rewrite
			rewrittenVar := operands[0]
			newExpr = Equality.Expr(rewrittenVar, NewTerm(metadataVar))
		} else { // No output var, just rewrite expr to metadataVar
			newExpr = NewExpr(NewTerm(metadataVar))
		}

		newExpr.Generated = true
		newExpr.Location = expr.Location
		body.Set(newExpr, i)
	}

	return errs
}

func isRegoMetadataCall(x *Expr) bool {
	if x.IsCall() {
		op := x.Operator()
		return RefEqual(op, Interned.Refs.RegoMetadataChain) || RefEqual(op, Interned.Refs.RegoMetadataRule)
	}
	return false
}

func isRegoMetadataChainCall(x *Expr) bool {
	return x.IsCall() && RefEqual(x.Operator(), Interned.Refs.RegoMetadataChain)
}

func isRegoMetadataRuleCall(x *Expr) bool {
	return x.IsCall() && RefEqual(x.Operator(), Interned.Refs.RegoMetadataRule)
}

func createMetadataChain(chain []*AnnotationsRef) (*Term, *Error) {
	metaTerms := make([]*Term, len(chain))
	for i, link := range chain {
		// Dropping leading 'data' element of path
		p := NewTerm(link.Path[1:].toArray())
		if link.Annotations != nil {
			annotObj, err := link.Annotations.toTerm()
			if err != nil {
				return nil, err
			}
			metaTerms[i] = ObjectTerm(
				Item(InternedTerm("path"), p),
				Item(InternedTerm("annotations"), annotObj),
			)
		} else {
			metaTerms[i] = ObjectTerm(Item(InternedTerm("path"), p))
		}
	}

	return ArrayTerm(metaTerms...), nil
}

func (c *Compiler) rewriteLocalVars() {
	var assignment bool

	argsVis := varVisitorPool.Get()
	argsStack := newLocalDeclaredVars()

	for _, name := range c.sorted {
		mod := c.Modules[name]
		gen := c.localvargen

		WalkRules(mod, func(rule *Rule) bool {
			argsVis.Clear()
			argsStack.Clear()

			hasArgs := len(rule.Head.Args) > 0
			if hasArgs {
				if c.strict {
					argsVis.WithParams(VarVisitorParams{SkipWildcardVars: true}).WalkArgs(rule.Head.Args)
				}
				c.rewriteLocalArgVars(gen, argsStack, rule)
			}
			unusedArgs := argsVis.vars

			// Rewrite local vars in each else-branch of the rule.
			// Note: this is done instead of a walk so that we can capture any unused function arguments
			// across else-branches.
			for rule := rule; rule != nil; rule = rule.Else {
				stack, errs := c.rewriteLocalVarsInRule(rule, unusedArgs, argsStack, gen)
				if !c.err(errs...) {
					return true
				}
				if !c.errRecoverable(stack.unused...) {
					return true
				}
				if stack.assignment {
					assignment = true
				}

				for arg := range unusedArgs {
					if stack.Count(arg) > 1 {
						delete(unusedArgs, arg)
					}
				}
			}

			if c.strict {
				// Report an error for each unused function argument
				for arg := range unusedArgs {
					err := NewError(
						CompileErr,
						rule.Head.Location,
						"unused argument %v. (hint: use _ (wildcard variable) instead)",
						arg,
					)
					if !c.errRecoverable(err) {
						return true
					}
				}
			}

			return true
		})
	}

	if assignment {
		c.Required.addBuiltinSorted(Assign)
	}

	varVisitorPool.Put(argsVis)
}

func (c *Compiler) rewriteLocalVarsInRule(
	rule *Rule,
	unusedArgs VarSet,
	argsStack *localDeclaredVars,
	gen *localVarGenerator,
) (*localDeclaredVars, Errors) {
	onlyScalars := !headMayHaveVars(rule.Head)

	var used VarSet

	if !onlyScalars {
		// Rewrite assignments contained in head of rule. Assignments can
		// occur in rule head if they're inside a comprehension. Note,
		// assigned vars in comprehensions in the head will be rewritten
		// first to preserve scoping rules. For example:
		//
		// p = [x | x := 1] { x := 2 } becomes p = [__local0__ | __local0__ = 1] { __local1__ = 2 }
		//
		// This behaviour is consistent scoping inside the body. For example:
		//
		// p = xs { x := 2; xs = [x | x := 1] } becomes p = xs { __local0__ = 2; xs = [__local1__ | __local1__ = 1] }
		nestedXform := &rewriteNestedHeadVarLocalTransform{
			gen:           gen,
			RewrittenVars: c.RewrittenVars,
			strict:        c.strict,
		}

		nxfVis := NewGenericVisitor(nestedXform.Visit)
		nxfVis.Walk(rule.Head)
		c.err(nestedXform.errs...) // NB(sr): This is a bit bogus -- Why not return them?
		c.errRecoverable(nestedXform.unused...)

		// Rewrite assignments in body.
		vis := varVisitorPool.Get()
		defer varVisitorPool.Put(vis)

		vis.WalkRef(rule.Head.Reference[1:])
		if rule.Head.Key != nil {
			vis.walkTerm(rule.Head.Key)
		}

		if rule.Head.Value != nil {
			switch v := rule.Head.Value.Value.(type) {
			case String, Boolean, Number, Null:
			case Var:
				vis.vars.Add(v)
				delete(unusedArgs, v)
			default:
				valueVars := rule.Head.Value.Vars()
				vis.vars.Update(valueVars)
				for k := range valueVars {
					delete(unusedArgs, k)
				}
			}
		}

		used = vis.Vars()
	}

	stack := argsStack.Copy()
	emptyBody := isEmptyBody(rule.Body)

	// A variable shadowing a built-in name (e.g. `count`) is allowed in Rego,
	// but if left un-rewritten later stages (type checking, arity, partial
	// eval) can mistake it for the built-in, causing spurious,
	// map-order-dependent errors (issue #3729). Rewrite such variables to
	// fresh locals, like `:=`-declared ones.
	//
	// Only variables bound in the body are rewritten. Excluded: head-only
	// references (stay unsafe-var errors), call operators (SkipRefCallHead),
	// and `with` targets/values (possible function mocks).
	if len(c.builtins) > 0 && !emptyBody {
		bodyVis := varVisitorPool.Get().WithParams(VarVisitorParams{
			SkipRefCallHead: true,
			SkipClosures:    true,
		})
		defer varVisitorPool.Put(bodyVis)

		for _, expr := range rule.Body {
			bodyVis.Walk(expr)
		}

		bodyVars := bodyVis.Vars()
		declaredInBody := declaredBodyVars(rule.Body)

		withVis := varVisitorPool.Get().WithParams(VarVisitorParams{SkipRefCallHead: true})
		defer varVisitorPool.Put(withVis)

		f := func(w *With) bool {
			withVis.Walk(w.Target.Value)
			withVis.Walk(w.Value.Value)
			return false
		}
		WalkWiths(rule, f)

		for _, v := range bodyVars.Sorted() {
			if _, ok := c.builtins[v.String()]; !ok {
				continue
			}
			if declaredInBody.Contains(v) || withVis.Vars().Contains(v) {
				continue
			}
			if _, ok := stack.Declared(v); ok {
				continue
			}
			stack.Insert(v, gen.Generate(), seenVar)
		}
	}

	body, declared, errs := rewriteLocalVars(gen, stack, used, rule.Body, c.strict)

	// For rewritten vars use the collection of all variables that
	// were in the stack at some point in time.
	maps.Copy(c.RewrittenVars, stack.rewritten)

	rule.Body = body

	if onlyScalars {
		return stack, errs
	}

	// Rewrite vars in head that refer to locally declared vars in the body.
	localXform := rewriteHeadVarLocalTransform{declared: declared}

	for i := range rule.Head.Args {
		rule.Head.Args[i], _ = transformTerm(localXform, rule.Head.Args[i])
	}

	for i := 1; i < len(rule.Head.Ref()); i++ {
		rule.Head.Reference[i], _ = transformTerm(localXform, rule.Head.Ref()[i])
	}
	if rule.Head.Key != nil {
		rule.Head.Key, _ = transformTerm(localXform, rule.Head.Key)
	}

	if rule.Head.Value != nil {
		rule.Head.Value, _ = transformTerm(localXform, rule.Head.Value)
	}
	return stack, errs
}

func headMayHaveVars(head *Head) bool {
	if head == nil {
		return false
	}
	for i := range head.Args {
		if !IsScalar(head.Args[i].Value) {
			return true
		}
	}
	if head.Key != nil && !IsScalar(head.Key.Value) {
		return true
	}
	if head.Value != nil && !IsScalar(head.Value.Value) {
		return true
	}
	ref := head.Ref()[1:]
	for i := range ref {
		if !IsScalar(ref[i].Value) {
			return true
		}
	}
	return false
}

type rewriteNestedHeadVarLocalTransform struct {
	gen           *localVarGenerator
	errs          Errors
	unused        Errors // strict-mode "unused var" diagnostics, see localDeclaredVars.unused
	RewrittenVars map[Var]Var
	strict        bool
}

func (xform *rewriteNestedHeadVarLocalTransform) Visit(x any) bool {
	if term, ok := x.(*Term); ok {
		if IsScalar(term.Value) {
			return false
		}

		stop := false
		stack := localDeclaredVarsPool.Get()
		defer func() {
			stack.Clear()
			localDeclaredVarsPool.Put(stack)
		}()

		switch x := term.Value.(type) {
		case *object:
			if !x.IsGround() {
				vis := NewGenericVisitor(xform.Visit)
				term.Value, _ = x.Map(func(k, v *Term) (*Term, *Term, error) {
					kcpy := k.Copy()
					vis.Walk(kcpy)
					vcpy := v.Copy()
					vis.Walk(vcpy)
					return kcpy, vcpy, nil
				})
			}
			stop = true
		case *set:
			if !x.IsGround() {
				vis := NewGenericVisitor(xform.Visit)
				term.Value, _ = x.Map(func(v *Term) (*Term, error) {
					vcpy := v.Copy()
					vis.Walk(vcpy)
					return vcpy, nil
				})
			}
			stop = true
		case *ArrayComprehension:
			xform.errs = rewriteDeclaredVarsInArrayComprehension(xform.gen, stack, x, xform.errs, xform.strict)
			stop = true
		case *SetComprehension:
			xform.errs = rewriteDeclaredVarsInSetComprehension(xform.gen, stack, x, xform.errs, xform.strict)
			stop = true
		case *ObjectComprehension:
			xform.errs = rewriteDeclaredVarsInObjectComprehension(xform.gen, stack, x, xform.errs, xform.strict)
			stop = true
		case *TemplateString:
			xform.errs = rewriteDeclaredVarsInTemplateString(xform.gen, stack, x, xform.errs, xform.strict)
			stop = true
		}

		maps.Copy(xform.RewrittenVars, stack.rewritten)
		xform.unused = append(xform.unused, stack.unused...)

		return stop
	}

	return false
}

type rewriteHeadVarLocalTransform struct {
	declared map[Var]Var
}

func (xform rewriteHeadVarLocalTransform) Transform(x any) (any, error) {
	if v, ok := x.(Var); ok {
		if gv, ok := xform.declared[v]; ok {
			return gv, nil
		}
	}
	return x, nil
}

func (c *Compiler) rewriteLocalArgVars(gen *localVarGenerator, stack *localDeclaredVars, rule *Rule) {
	vis := &ruleArgLocalRewriter{stack: stack, gen: gen}
	vis.gv = &GenericVisitor{f: vis.visit}
	for _, arg := range rule.Head.Args {
		vis.gv.Walk(arg)
	}

	c.err(vis.errs...)
}

type ruleArgLocalRewriter struct {
	stack *localDeclaredVars
	gen   *localVarGenerator
	gv    *GenericVisitor
	errs  []*Error
}

func (vis *ruleArgLocalRewriter) visit(a any) bool {
	t, ok := a.(*Term)
	if !ok {
		return false
	}
	switch v := t.Value.(type) {
	case Var:
		gv, ok := vis.stack.Declared(v)
		if ok {
			vis.stack.Seen(v)
		} else {
			gv = vis.gen.Generate()
			vis.stack.Insert(v, gv, argVar)
		}
		t.Value = gv
		return true
	case *object:
		if cpy, err := v.Map(func(k, v *Term) (*Term, *Term, error) {
			vcpy := v.Copy()
			vis.gv.Walk(vcpy)
			return k, vcpy, nil
		}); err != nil {
			vis.errs = append(vis.errs, newErrorString(CompileErr, t.Location, err.Error()))
		} else {
			t.Value = cpy
		}
		return true
	case Null, Boolean, Number, String, *ArrayComprehension, *SetComprehension, *ObjectComprehension, Set, *TemplateString:
		// Scalars are no-ops. Comprehensions and template-strings are handled above. Sets must not
		// contain variables.
		return true
	case Call:
		vis.errs = append(vis.errs, NewError(CompileErr, t.Location, "rule arguments cannot contain calls"))
		return true
	}
	// Recurse on refs and arrays. Any embedded variables can be rewritten.
	return false
}

func (c *Compiler) rewriteWithModifiers() {
	f := newEqualityFactory(c.localvargen)
	t := GenericTransformer{f: func(x any) (any, error) {
		body, ok := x.(Body)
		if !ok {
			return x, nil
		}
		body, err := rewriteWithModifiersInBody(c, c.unsafeBuiltinsMap, f, body)
		if err != nil {
			c.err(err)
		}

		return body, nil
	}}

	for _, name := range c.sorted {
		mod := c.Modules[name]
		// As above: a module with no with modifier would be rebuilt unchanged.
		if !containsWith(mod) {
			continue
		}

		_, _ = Transform(t, mod) // ignore error
	}
}

func (c *Compiler) setModuleTree() {
	c.ModuleTree = NewModuleTree(c.Modules)
}

func (c *Compiler) setRuleTree() {
	c.RuleTree = NewRuleTree(c.ModuleTree)

	// Add tree nodes for external source paths so evaluation knows to look there
	var defaults *defaultBuiltins
	c.externalSources.Iter(func(pkgRef Ref, source ExternalRuleSource) bool {
		ri, err := source.Init(context.TODO(), pkgRef)
		if err != nil {
			c.err(NewError(CompileErr, nil, "failed to initialize external rule source for ref %v: %v", pkgRef, err))
			return true
		}
		c.RuleTree.add(pkgRef, ri)
		if defaults == nil {
			defaults = newDefaultBuiltins()
		}
		if node := c.RuleTree.Find(pkgRef); node != nil && node.External != nil {
			node.External.defaultBuiltins = defaults
		}
		return false
	})
	c.addLazySets()
}

// defaultBuiltins is the built-in function state Compiler.init sets up for a
// compiler without capabilities or built-ins of its own, like the ones
// ExternalIndex.Tree creates. Compilers only read it, so they can share it.
type defaultBuiltins struct {
	capabilities *Capabilities
	builtins     map[string]*Builtin
	deprecated   map[string]struct{}
	types        *TypeEnv
}

func newDefaultBuiltins() *defaultBuiltins {
	c := NewCompiler()
	c.init()
	return &defaultBuiltins{
		capabilities: c.capabilities,
		builtins:     c.builtins,
		deprecated:   c.deprecatedBuiltinsMap,
		types:        c.TypeEnv,
	}
}

func (c *Compiler) setGraph() {
	list := func(r Ref) []*Rule {
		return c.GetRulesDynamicWithOpts(r, RulesOptions{IncludeHiddenModules: true})
	}
	c.Graph = NewGraph(c.Modules, list)
	c.addLazyDependencies()
}

type queryCompiler struct {
	compiler              *Compiler
	qctx                  *QueryContext
	typeEnv               *TypeEnv
	rewritten             map[Var]Var
	refSubjects           map[Var]Value
	dedupedRefs           map[*Expr][]Ref
	after                 map[string][]QueryCompilerStageDefinition
	unsafeBuiltins        map[string]struct{}
	comprehensionIndices  map[*Term]*ComprehensionIndex
	enablePrintStatements bool
}

func newQueryCompiler(compiler *Compiler) QueryCompiler {
	qc := &queryCompiler{
		compiler:             compiler,
		qctx:                 nil,
		after:                map[string][]QueryCompilerStageDefinition{},
		comprehensionIndices: map[*Term]*ComprehensionIndex{},
	}
	return qc
}

func (qc *queryCompiler) WithStrict(strict bool) QueryCompiler {
	qc.compiler.WithStrict(strict)
	return qc
}

func (qc *queryCompiler) WithEnablePrintStatements(yes bool) QueryCompiler {
	qc.enablePrintStatements = yes
	return qc
}

func (qc *queryCompiler) WithContext(qctx *QueryContext) QueryCompiler {
	qc.qctx = qctx
	return qc
}

func (qc *queryCompiler) WithStageAfter(after string, stage QueryCompilerStageDefinition) QueryCompiler {
	qc.after[after] = append(qc.after[after], stage)
	return qc
}

func (qc *queryCompiler) WithStageAfterID(after StageID, stage QueryCompilerStageDefinition) QueryCompiler {
	return qc.WithStageAfter(string(after), stage)
}

func (qc *queryCompiler) WithUnsafeBuiltins(unsafe map[string]struct{}) QueryCompiler {
	qc.unsafeBuiltins = unsafe
	return qc
}

func (qc *queryCompiler) RewrittenVars() map[Var]Var {
	return qc.rewritten
}

func (qc *queryCompiler) ComprehensionIndex(term *Term) *ComprehensionIndex {
	if result, ok := qc.comprehensionIndices[term]; ok {
		return result
	} else if result, ok := qc.compiler.comprehensionIndices[term]; ok {
		return result
	}
	return nil
}

func (qc *queryCompiler) runStage(metricName string, qctx *QueryContext, query Body, s func(*QueryContext, Body) (Body, error)) (Body, error) {
	if qc.compiler.metrics != nil {
		qc.compiler.metrics.Timer(metricName).Start()
		defer qc.compiler.metrics.Timer(metricName).Stop()
	}
	return s(qctx, query)
}

func (qc *queryCompiler) runStageAfter(metricName string, query Body, s QueryCompilerStage) (Body, error) {
	if qc.compiler.metrics != nil {
		qc.compiler.metrics.Timer(metricName).Start()
		defer qc.compiler.metrics.Timer(metricName).Stop()
	}
	return s(qc, query)
}

type queryStage = struct {
	name       StageID
	metricName string
	f          func(*QueryContext, Body) (Body, error)
}

func (qc *queryCompiler) Compile(query Body) (Body, error) {
	if len(query) == 0 {
		return nil, Errors{NewError(CompileErr, nil, "empty query cannot be compiled")}
	}

	query = query.Copy()

	stages := []queryStage{
		{StageCheckKeywordOverrides, "query_compile_stage_check_keyword_overrides", qc.checkKeywordOverrides},
		{StageResolveRefs, "query_compile_stage_resolve_refs", qc.resolveRefs},
		{StageRewriteLocalVars, "query_compile_stage_rewrite_local_vars", qc.rewriteLocalVars},
		{StageRewriteTemplateStrings, "compile_stage_rewrite_template_strings", qc.rewriteTemplateStrings},
		{StageCheckVoidCalls, "query_compile_stage_check_void_calls", qc.checkVoidCalls},
		{StageRewritePrintCalls, "query_compile_stage_rewrite_print_calls", qc.rewritePrintCalls},
		{StageRewriteExprTerms, "query_compile_stage_rewrite_expr_terms", qc.rewriteExprTerms},
		{StageRewriteComprehensionTerms, "query_compile_stage_rewrite_comprehension_terms", qc.rewriteComprehensionTerms},
		{StageRewriteWithValues, "query_compile_stage_rewrite_with_values", qc.rewriteWithModifiers},
		{StageCheckUndefinedFuncs, "query_compile_stage_check_undefined_funcs", qc.checkUndefinedFuncs},
		{StageCheckSafety, "query_compile_stage_check_safety", qc.checkSafety},
		{StageRewriteLogicalAnd, "query_compile_stage_rewrite_logical_and", qc.rewriteLogicalAnd},
		{StageRewriteDynamicTerms, "query_compile_stage_rewrite_dynamic_terms", qc.rewriteDynamicTerms}, // see recordSubjectNoCopy
		{StageCheckTypes, "query_compile_stage_check_types", qc.checkTypes},
		{StageCheckUnsafeBuiltins, "query_compile_stage_check_unsafe_builtins", qc.checkUnsafeBuiltins},
		{StageCheckDeprecatedBuiltins, "query_compile_stage_check_deprecated_builtins", qc.checkDeprecatedBuiltins},
	}
	if qc.compiler.evalMode == EvalModeTopdown {
		stages = append(stages, queryStage{"BuildComprehensionIndex", "query_compile_stage_build_comprehension_index", qc.buildComprehensionIndices})
	}

	qctx := qc.qctx.Copy()
	defer func() {
		qc.dedupedRefs = nil
	}()

	for _, s := range stages {
		var err error
		query, err = qc.runStage(s.metricName, qctx, query, s.f)
		if err != nil {
			return nil, qc.applyErrorLimit(err)
		}
		for _, s := range qc.after[string(s.name)] {
			query, err = qc.runStageAfter(s.MetricName, query, s.Stage)
			if err != nil {
				return nil, qc.applyErrorLimit(err)
			}
		}
	}

	return query, nil
}

func (qc *queryCompiler) TypeEnv() *TypeEnv {
	return qc.typeEnv
}

func (qc *queryCompiler) applyErrorLimit(err error) error {
	if errs, ok := errors.AsType[Errors](err); ok {
		if qc.compiler.maxErrs > 0 && len(errs) > qc.compiler.maxErrs {
			err = append(errs[:qc.compiler.maxErrs], errLimitReached)
		}
	}
	return err
}

func (qc *queryCompiler) checkKeywordOverrides(_ *QueryContext, body Body) (Body, error) {
	if qc.compiler.strict {
		if errs := checkRootDocumentOverrides(body); len(errs) > 0 {
			return nil, errs
		}
	}
	return body, nil
}

func (qc *queryCompiler) resolveRefs(qctx *QueryContext, body Body) (Body, error) {
	var globals map[Var]*usedRef

	if qctx != nil {
		pkg := qctx.Package
		// Query compiler ought to generate a package if one was not provided and one or more imports were provided.
		// The generated package name could even be an empty string to avoid conflicts (it doesn't have to be valid syntactically)
		if pkg == nil && len(qctx.Imports) > 0 {
			pkg = emptyPackage
		}
		if pkg != nil {
			ruleExports := qc.compiler.getExport(pkg.Path)
			globals = getGlobals(qctx.Package, ruleExports, qctx.Imports)
			qctx.Imports = nil
		}
	}

	ignore := &declaredVarStack{declaredBodyVars(body)}

	return resolveRefsInBody(globals, ignore, body), nil
}

func (*queryCompiler) rewriteComprehensionTerms(_ *QueryContext, body Body) (Body, error) {
	gen := newLocalVarGenerator("q", body)
	f := newEqualityFactory(gen)
	node, err := rewriteComprehensionTerms(f, body)
	if err != nil {
		return nil, err
	}
	return node.(Body), nil
}

func (qc *queryCompiler) rewriteLogicalAnd(_ *QueryContext, body Body) (Body, error) {
	return flattenLogicalAndBody(body, ReservedVars.Copy(), qc.compiler.builtins, qc.compiler.GetArity), nil
}

func (qc *queryCompiler) rewriteDynamicTerms(_ *QueryContext, body Body) (Body, error) {
	gen := newLocalVarGenerator("q", body)
	f := newEqualityFactory(gen)
	body = rewriteDynamics(f, body)
	qc.refSubjects = mergeRefSubjects(qc.refSubjects, gen.subjects)
	qc.dedupedRefs = gen.dedupedRefs
	return body, nil
}

func (qc *queryCompiler) rewriteExprTerms(_ *QueryContext, body Body) (Body, error) {
	gen := newLocalVarGenerator("q", body)
	body = rewriteExprTermsInBody(gen, body)
	qc.refSubjects = gen.subjects
	return body, nil
}

func (qc *queryCompiler) rewriteLocalVars(_ *QueryContext, body Body) (Body, error) {
	gen := newLocalVarGenerator("q", body)
	stack := newLocalDeclaredVars()
	body, _, err := rewriteLocalVars(gen, stack, nil, body, qc.compiler.strict)
	err = append(err, stack.unused...)
	if len(err) != 0 {
		return nil, err
	}

	// The vars returned during the rewrite will include all seen vars,
	// even if they're not declared with an assignment operation. We don't
	// want to include these inside the rewritten set though.
	qc.rewritten = maps.Clone(stack.rewritten)

	return body, nil
}

func (qc *queryCompiler) rewriteTemplateStrings(_ *QueryContext, body Body) (Body, error) {
	gen := newLocalVarGenerator("q", body)
	tsr := rewriterFromQueryCompiler(qc, gen)
	if _, _, errs := rewriteTemplateStrings(tsr, ReservedVars, body); len(errs) > 0 {
		return nil, errs
	}
	return body, nil
}

func (qc *queryCompiler) rewritePrintCalls(_ *QueryContext, body Body) (Body, error) {
	if !qc.enablePrintStatements {
		_, cpy := erasePrintCallsInBody(body)
		return cpy, nil
	}
	gen := newLocalVarGenerator("q", body)
	if _, errs := rewritePrintCalls(gen, qc.compiler.GetArity, ReservedVars, qc.RewrittenVars(), body); len(errs) > 0 {
		return nil, errs
	}
	return body, nil
}

func (qc *queryCompiler) checkVoidCalls(_ *QueryContext, body Body) (Body, error) {
	if errs := checkVoidCalls(qc.compiler.TypeEnv, body); len(errs) > 0 {
		return nil, errs
	}
	return body, nil
}

func (qc *queryCompiler) checkUndefinedFuncs(_ *QueryContext, body Body) (Body, error) {
	if errs := checkUndefinedFuncs(qc.compiler.TypeEnv, body, qc.compiler.GetArity, qc.rewritten); len(errs) > 0 {
		return nil, errs
	}
	return body, nil
}

func (qc *queryCompiler) checkSafety(_ *QueryContext, body Body) (Body, error) {
	safe := ReservedVars.Copy()
	reordered, unsafe := reorderBodyForSafety(qc.compiler.builtins, qc.compiler.GetArity, safe, body)
	if errs := safetyErrorSlice(unsafe, qc.RewrittenVars(), ""); len(errs) > 0 {
		return nil, errs
	}
	return reordered, nil
}

func (qc *queryCompiler) checkTypes(_ *QueryContext, body Body) (Body, error) {
	var errs Errors
	checker := newTypeChecker().
		WithSchemaSet(qc.compiler.schemaSet).
		WithInputType(qc.compiler.inputType).
		WithDependentsResolver(qc.compiler.dependentRuleRefs).
		WithVarRewriter(rewriteRefErrVars(qc.refSubjects, qc.rewritten, qc.compiler.RewrittenVars)).
		WithDedupedRefs(qc.dedupedRefs)
	qc.typeEnv, errs = checker.CheckBody(qc.compiler.TypeEnv, body)
	checker.WithDedupedRefs(nil)
	qc.dedupedRefs = nil
	if len(errs) > 0 {
		return nil, errs
	}

	return body, nil
}

func (qc *queryCompiler) checkUnsafeBuiltins(_ *QueryContext, body Body) (Body, error) {
	errs := checkUnsafeBuiltins(qc.unsafeBuiltinsMap(), body)
	if len(errs) > 0 {
		return nil, errs
	}
	return body, nil
}

func (qc *queryCompiler) unsafeBuiltinsMap() map[string]struct{} {
	if qc.unsafeBuiltins != nil {
		return qc.unsafeBuiltins
	}
	return qc.compiler.unsafeBuiltinsMap
}

func (qc *queryCompiler) checkDeprecatedBuiltins(_ *QueryContext, body Body) (Body, error) {
	if qc.compiler.strict {
		errs := checkDeprecatedBuiltins(qc.compiler.deprecatedBuiltinsMap, body)
		if len(errs) > 0 {
			return nil, errs
		}
	}
	return body, nil
}

func (qc *queryCompiler) rewriteWithModifiers(_ *QueryContext, body Body) (Body, error) {
	f := newEqualityFactory(newLocalVarGenerator("q", body))
	body, err := rewriteWithModifiersInBody(qc.compiler, qc.unsafeBuiltinsMap(), f, body)
	if err != nil {
		return nil, Errors{err}
	}
	return body, nil
}

func (qc *queryCompiler) buildComprehensionIndices(_ *QueryContext, body Body) (Body, error) {
	// NOTE(tsandall): The query compiler does not have a metrics object so we
	// cannot record index metrics currently.
	_ = buildComprehensionIndices(qc.compiler.debug, qc.compiler.GetArity, ReservedVars, qc.RewrittenVars(), body, qc.comprehensionIndices)
	return body, nil
}

// ComprehensionIndex specifies how the comprehension term can be indexed. The keys
// tell the evaluator what variables to use for indexing. In the future, the index
// could be expanded with more information that would allow the evaluator to index
// a larger fragment of comprehensions (e.g., by closing over variables in the outer
// query.)
type ComprehensionIndex struct {
	Term *Term
	Keys []*Term
}

func (ci *ComprehensionIndex) String() string {
	if ci == nil {
		return ""
	}
	return fmt.Sprintf("<keys: %v>", NewArray(ci.Keys...))
}

func buildComprehensionIndices(
	dbg debug.Debug,
	arity func(Ref) int,
	candidates VarSet,
	rwVars map[Var]Var,
	node Body,
	result map[*Term]*ComprehensionIndex,
) (n uint64) {
	cpy := candidates.Copy()
	vis := varVisitorPool.Get()
	defer varVisitorPool.Put(vis)

	bodyTypeVisitor.walkBody(node, func(b Body) bool {
		for _, expr := range b {
			index := getComprehensionIndex(dbg, arity, cpy, rwVars, expr, vis)
			if index != nil {
				result[index.Term] = index
				n++
			}
			// Any variables appearing in the expressions leading up to the comprehension
			// are fair-game to be used as index keys.
			vis = vis.Clear().WithParams(VarVisitorParams{SkipClosures: true, SkipRefCallHead: true})
			old := vis.vars
			vis.vars = cpy
			vis.Walk(expr)
			vis.vars = old
		}
		return false
	})
	return n
}

func getComprehensionIndex(
	dbg debug.Debug,
	arity func(Ref) int,
	candidates VarSet,
	rwVars map[Var]Var,
	expr *Expr,
	vis *VarVisitor,
) *ComprehensionIndex {
	// Ignore everything except <var> = <comprehension> expressions. Extract
	// the comprehension term from the expression.
	if !expr.IsEquality() || expr.Negated || len(expr.With) > 0 {
		// No debug message, these are assumed to be known hinderances
		// to comprehension indexing.
		return nil
	}

	var term *Term

	lhs, rhs := expr.Operand(0), expr.Operand(1)

	if _, ok := lhs.Value.(Var); ok && IsComprehension(rhs.Value) {
		term = rhs
	} else if _, ok := rhs.Value.(Var); ok && IsComprehension(lhs.Value) {
		term = lhs
	}

	if term == nil {
		// no debug for this, it's the ordinary "nothing to do here" case
		return nil
	}

	// Ignore comprehensions that contain expressions that close over variables
	// in the outer body if those variables are not also output variables in the
	// comprehension body. In other words, ignore comprehensions that we cannot
	// safely evaluate without bindings from the outer body. For example:
	//
	// 	x = [1]
	//	[true | data.y[z] = x]     # safe to evaluate w/o outer body
	//	[true | data.y[z] = x[0]]  # NOT safe to evaluate because 'x' would be unsafe.
	//
	// By identifying output variables in the body we also know what to index on by
	// intersecting with candidate variables from the outer query.
	//
	// For example:
	//
	//	x = data.foo[_]
	//	_ = [y | data.bar[y] = x]      # index on 'x'
	//
	// This query goes from O(data.foo*data.bar) to O(data.foo+data.bar).
	var body Body

	switch x := term.Value.(type) {
	case *ArrayComprehension:
		body = x.Body
	case *SetComprehension:
		body = x.Body
	case *ObjectComprehension:
		body = x.Body
	}

	vis = vis.Clear().WithParams(SafetyCheckVisitorParams)
	outputs := outputVarsForBody(body, arity, ReservedVars, vis)

	vis.Clear().WithParams(SafetyCheckVisitorParams).WalkBody(body)
	unsafe := vis.Vars().Diff(outputs)

	if unsafe.DiffCount(ReservedVars) > 0 {
		unsafe = unsafe.Diff(ReservedVars)
		dbg.Printf("%s: comprehension index: unsafe vars: %v", expr.Location, unsafe)
		return nil
	}

	// Similarly, ignore comprehensions that contain references with output variables
	// that intersect with the candidates. Indexing these comprehensions could worsen
	// performance.
	regressionVis := newComprehensionIndexRegressionCheckVisitor(candidates)
	regressionVis.Walk(body)
	if regressionVis.worse {
		dbg.Printf("%s: comprehension index: output vars intersect candidates", expr.Location)
		return nil
	}

	// Check if any nested comprehensions close over candidates. If any intersection is found
	// the comprehension cannot be cached because it would require closing over the candidates
	// which the evaluator does not support today.
	nestedVis := newComprehensionIndexNestedCandidateVisitor(candidates)
	nestedVis.Walk(body)
	if nestedVis.found {
		dbg.Printf("%s: comprehension index: nested comprehensions close over candidates", expr.Location)
		return nil
	}

	// Make a sorted set of variable names that will serve as the index key set.
	// Sort to ensure deterministic indexing. In future this could be relaxed
	// if we can decide that one ordering is better than another. If the set is
	// empty, there is no indexing to do.
	indexVars := candidates.Intersect(outputs)
	if len(indexVars) == 0 {
		dbg.Printf("%s: comprehension index: no index vars", expr.Location)
		return nil
	}

	result := util.SortedFunc(util.MapKeys(indexVars, ToTerm), TermValueCompare)
	debugRes := make([]*Term, len(result))
	for i, r := range result {
		if o, ok := rwVars[r.Value.(Var)]; ok {
			debugRes[i] = NewTerm(o)
		} else {
			debugRes[i] = r
		}
	}
	dbg.Printf("%s: comprehension index: built with keys: %v", expr.Location, debugRes)
	return &ComprehensionIndex{Term: term, Keys: result}
}

type comprehensionIndexRegressionCheckVisitor struct {
	candidates VarSet
	seen       VarSet
	worse      bool
}

func newComprehensionIndexRegressionCheckVisitor(candidates VarSet) *comprehensionIndexRegressionCheckVisitor {
	return &comprehensionIndexRegressionCheckVisitor{
		candidates: candidates,
		seen:       NewVarSet(),
	}
}

func (vis *comprehensionIndexRegressionCheckVisitor) Walk(body Body) {
	gv := NewGenericVisitor(vis.visit)
	for _, expr := range body {
		gv.Walk(expr)
	}
}

func (vis *comprehensionIndexRegressionCheckVisitor) visit(x any) bool {
	if !vis.worse {
		switch x := x.(type) {
		case *Expr:
			operands := x.Operands()
			if pos := comprehensionIndexDenylist[x.Operator().String()]; pos > 0 && pos < len(operands) {
				vis.assertEmptyIntersection(operands[pos].Vars())
			}
		case Ref:
			vis.assertEmptyIntersection(x.OutputVars())
		case Var:
			vis.seen.Add(x)
		// Always skip comprehensions. We do not have to visit their bodies here.
		case *ArrayComprehension, *SetComprehension, *ObjectComprehension:
			return true
		}
	}
	return vis.worse
}

func (vis *comprehensionIndexRegressionCheckVisitor) assertEmptyIntersection(vs VarSet) {
	for v := range vs {
		if vis.candidates.Contains(v) && !vis.seen.Contains(v) {
			vis.worse = true
			return
		}
	}
}

type comprehensionIndexNestedCandidateVisitor struct {
	candidates VarSet
	found      bool
}

func newComprehensionIndexNestedCandidateVisitor(candidates VarSet) *comprehensionIndexNestedCandidateVisitor {
	return &comprehensionIndexNestedCandidateVisitor{
		candidates: candidates,
	}
}

func (vis *comprehensionIndexNestedCandidateVisitor) Walk(body Body) {
	gv := NewGenericVisitor(vis.visit)
	for _, expr := range body {
		gv.Walk(expr)
	}
}

func (vis *comprehensionIndexNestedCandidateVisitor) visit(x any) bool {
	if vis.found {
		return true
	}

	if v, ok := x.(Value); ok && IsComprehension(v) {
		varVis := varVisitorPool.Get().WithParams(VarVisitorParams{SkipRefHead: true})
		varVis.Walk(v)
		vis.found = len(varVis.Vars().Intersect(vis.candidates)) > 0
		varVisitorPool.Put(varVis)

		return true
	}

	return false
}

// ModuleTreeNode represents a node in the module tree. The module
// tree is keyed by the package path.
type ModuleTreeNode struct {
	Key      Value
	Modules  []*Module
	Children map[Value]*ModuleTreeNode
	Hide     bool
}

func (n *ModuleTreeNode) String() string {
	var rules []string
	for _, m := range n.Modules {
		for _, r := range m.Rules {
			rules = append(rules, r.Head.String())
		}
	}
	return fmt.Sprintf("<ModuleTreeNode key:%v children:%v rules:%v hide:%v>", n.Key, n.Children, rules, n.Hide)
}

// NewModuleTree returns a new ModuleTreeNode that represents the root
// of the module tree populated with the given modules.
func NewModuleTree(mods map[string]*Module) *ModuleTreeNode {
	root := &ModuleTreeNode{
		Children: map[Value]*ModuleTreeNode{},
	}
	for _, name := range util.KeysSorted(mods) {
		m := mods[name]
		node := root
		for i, x := range m.Package.Path {
			c, ok := node.Children[x.Value]
			if !ok {
				var hide bool
				if i == 1 && SystemDocumentKey.Equal(x.Value) {
					hide = true
				}
				c = &ModuleTreeNode{
					Key:      x.Value,
					Children: map[Value]*ModuleTreeNode{},
					Hide:     hide,
				}
				node.Children[x.Value] = c
			}
			node = c
		}
		node.Modules = append(node.Modules, m)
	}
	return root
}

// Size returns the number of modules in the tree.
func (n *ModuleTreeNode) Size() int {
	s := len(n.Modules)
	for _, c := range n.Children {
		s += c.Size()
	}
	return s
}

// Child returns n's child with key k.
func (n *ModuleTreeNode) child(k Value) *ModuleTreeNode {
	switch k.(type) {
	case String, Var:
		return n.Children[k]
	}
	return nil
}

// Find dereferences ref along the tree. ref[0] is converted to a String
// for convenience.
func (n *ModuleTreeNode) find(ref Ref) (*ModuleTreeNode, Ref) {
	if v, ok := ref[0].Value.(Var); ok {
		ref = Ref{StringTerm(string(v))}.Concat(ref[1:])
	}
	node := n
	for i, r := range ref {
		next := node.child(r.Value)
		if next == nil {
			tail := make(Ref, len(ref)-i)
			tail[0] = VarTerm(string(ref[i].Value.(String)))
			copy(tail[1:], ref[i+1:])
			return node, tail
		}
		node = next
	}
	return node, nil
}

// DepthFirst performs a depth-first traversal of the module tree rooted at n.
// If f returns true, traversal will not continue to the children of n.
func (n *ModuleTreeNode) DepthFirst(f func(*ModuleTreeNode) bool) {
	if f(n) {
		return
	}
	for _, node := range n.Children {
		node.DepthFirst(f)
	}
}

// TreeNode represents a node in the rule tree. The rule tree is keyed by
// rule path.
type TreeNode struct {
	Values   []*Rule
	Sorted   []Value
	Key      Value
	External *ExternalIndex
	Index    RuleIndex
	Children map[Value]*TreeNode
	Hide     bool
}

func (n *TreeNode) String() string {
	return fmt.Sprintf("<TreeNode key:%v values:%v sorted:%v hide:%v>", n.Key, n.Values, n.Sorted, n.Hide)
}

// NewRuleTree returns a new TreeNode that represents the root
// of the rule tree populated with the given rules.
func NewRuleTree(mtree *ModuleTreeNode) *TreeNode {
	root := TreeNode{
		Key: mtree.Key,
	}

	mtree.DepthFirst(func(m *ModuleTreeNode) bool {
		for _, mod := range m.Modules {
			if len(mod.Rules) == 0 {
				root.add(mod.Package.Path, nil)
			}
			for _, rule := range mod.Rules {
				root.add(rule.Ref().GroundPrefix(), rule)
			}
		}
		return false
	})

	// ensure that data.system's TreeNode is hidden
	node, tail := root.find(DefaultRootRef.Append(NewTerm(SystemDocumentKey)))
	if len(tail) == 0 { // found
		node.Hide = true
	}

	root.DepthFirst(func(x *TreeNode) bool {
		slices.SortFunc(x.Sorted, Value.Compare)
		return false
	})

	return &root
}

func (n *TreeNode) add(path Ref, val any) {
	node, tail := n.find(path)
	if len(tail) > 0 {
		sub := treeNodeFromRef(path, tail, val)
		if node.Children == nil {
			node.Children = make(map[Value]*TreeNode, 1)
		}
		node.Children[sub.Key] = sub
		node.Sorted = append(node.Sorted, sub.Key)
	} else if val != nil {
		switch val := val.(type) {
		case *Rule:
			node.Values = append(node.Values, val)
		case ExternalRuleIndex:
			node.External = &ExternalIndex{
				Index: val,
				Ref:   path,
			}
		}
	}
}

// ExternalIndex ties an ExternalRuleSource-provided index to the package Ref it
// serves. It is internal plumbing exported only so the topdown evaluator can
// reach it across the ast/topdown package boundary; it is not part of OPA's
// supported public API and may change without notice. The stable surface for
// implementing external rule sources is the ExternalRuleSource and
// ExternalRuleIndex interfaces.
type ExternalIndex struct {
	Index ExternalRuleIndex
	Ref   Ref

	// defaultBuiltins holds the built-in function state for the compiler of
	// each lookup to start from. Without it, that compiler sets it up itself.
	defaultBuiltins *defaultBuiltins
}

// Tree resolves external rules for prefix, using resolver to resolve references
// while building search queries. Passing a save-set-aware resolver (e.g. the
// topdown evaluator) lets sources that opt into
// ExternalSourceOptions.DistinguishAbsentFromUnknown distinguish absent input
// from values that are unknown under partial evaluation.
//
// params carries the ground key values that followed the registered prefix for
// a parametrized source (see ParametrizedExternalRuleIndex); it is nil for
// conventional sources. The returned subtree is always rooted at prefix (the
// registered ref), regardless of params — the evaluator layers the parameter
// levels back on top.
//
// Like ExternalIndex, Tree is internal plumbing exported only for the topdown
// evaluator. It is not part of OPA's supported public API and may change
// without notice.
func (ei *ExternalIndex) Tree(ctx context.Context, rt *TreeNode, prefix Ref, params []Value, resolver ValueResolver, m metrics.Metrics, reqMD map[string]any, respMD map[string]any) (*TreeNode, ExternalRuleIndex, error) {
	o := ei.Index.Opts()

	// Select the resolver handed to the source. By default we wrap the caller's
	// resolver so external sources see the legacy behavior (absent and unknown
	// both collapse to UnknownValueErr, non-input refs are never resolved).
	// Sources that set DistinguishAbsentFromUnknown receive the caller's
	// save-set-aware resolver unchanged, letting them tell absent from unknown.
	lookupResolver := resolver
	switch {
	case lookupResolver == nil:
		lookupResolver = unknownResolver{}
	case o == nil || !o.DistinguishAbsentFromUnknown:
		lookupResolver = legacyExternalResolver{inner: lookupResolver}
	}

	rules, updatedIndex, err := ei.Index.Lookup(ctx,
		LookupResolver(lookupResolver),
		LookupMetrics(m),
		LookupRequestMetadata(reqMD),
		LookupResponseMetadata(respMD),
		LookupParams(params),
	)
	if err != nil {
		return nil, nil, err
	}
	c0 := NewCompiler()
	c0.defaultBuiltins = ei.defaultBuiltins

	if o != nil {
		if len(o.SkippedStages) > 0 {
			c0.WithSkipStages(o.SkippedStages...)
		}

		if len(o.VisibleRefs) > 0 {
			visible := o.VisibleRefs
			c0.WithVirtual(func(ref Ref) bool {
				return slices.ContainsFunc(visible, ref.HasPrefix) && rt.isVirtual(ref)
			})
		}
	}

	modules := make(map[string]*Module)
	for _, rule := range rules {
		pkgPathStr := rule.Module.Package.Path.String()
		if mod, exists := modules[pkgPathStr]; exists {
			mod.Rules = append(mod.Rules, rule)
		} else {
			modules[pkgPathStr] = &Module{
				Package: &Package{Path: rule.Module.Package.Path},
				Rules:   []*Rule{rule},
			}
		}
	}
	if m != nil {
		t := m.Timer("external_lookup_compile_module")
		t.Start()
		defer t.Stop()
	}
	c0.Compile(modules)
	if c0.Failed() {
		return nil, nil, c0.Errors
	}

	node := c0.RuleTree.Find(prefix)
	return node, updatedIndex, nil
}

// legacyExternalResolver reproduces the historical external-source resolver
// behavior on top of an arbitrary (typically save-set-aware) resolver: only
// input references are resolvable, and any input reference that does not
// resolve to a concrete value is reported as UnknownValueErr. This collapses
// "absent from the concrete input" and "symbolic under partial evaluation"
// into a single signal, matching what external sources saw before
// ExternalSourceOptions.DistinguishAbsentFromUnknown existed.
type legacyExternalResolver struct {
	inner ValueResolver
}

func (r legacyExternalResolver) Resolve(ref Ref) (v Value, err error) {
	if !ref.HasPrefix(InputRootRef) {
		err = UnknownValueErr{}
	} else if v, err = r.inner.Resolve(ref); err == nil && v == nil {
		err = UnknownValueErr{}
	}
	return v, err
}

// unknownResolver treats every reference as unknown. It is used as a safe
// fallback when Tree is invoked without a resolver.
type unknownResolver struct{}

func (unknownResolver) Resolve(Ref) (Value, error) { return nil, UnknownValueErr{} }

// Size returns the number of rules in the tree.
func (n *TreeNode) Size() (s int) {
	for _, c := range n.Children {
		s += c.Size()
	}
	return s + len(n.Values)
}

// Child returns n's child with key k.
func (n *TreeNode) Child(k Value) *TreeNode {
	switch k.(type) {
	case Ref, Call:
		return nil
	default:
		return n.Children[k]
	}
}

// Find dereferences ref along the tree
func (n *TreeNode) Find(ref Ref) *TreeNode {
	node := n
	for _, r := range ref {
		node = node.Child(r.Value)
		if node == nil {
			return nil
		}
	}
	return node
}

// Iteratively dereferences ref along the node's subtree.
// - If matching fails immediately, the tail will contain the full ref.
// - Partial matching will result in a tail of non-zero length.
// - A complete match will result in a 0 length tail.
func (n *TreeNode) find(ref Ref) (*TreeNode, Ref) {
	node := n
	for i := range ref {
		next := node.Child(ref[i].Value)
		if next == nil {
			tail := make(Ref, len(ref)-i)
			copy(tail, ref[i:])
			return node, tail
		}
		node = next
	}
	return node, nil
}

// DepthFirst performs a depth-first traversal of the rule tree rooted at n. If
// f returns true, traversal will not continue to the children of n.
// DepthFirst calls f on n and then, in key order, on everything below it. The
// order is the map's own otherwise, and callers building an index from what they
// walk hand the order on to their results.
func (n *TreeNode) DepthFirst(f func(*TreeNode) bool) {
	if f(n) {
		return
	}
	if len(n.Children) < 2 {
		for _, node := range n.Children { // no order to choose, and no slice to build
			node.DepthFirst(f)
		}
		return
	}
	for _, key := range util.KeysSortedFunc(n.Children, Value.Compare) {
		n.Children[key].DepthFirst(f)
	}
}

func (c *Compiler) isVirtual(ref Ref) bool {
	return (c.injectedVirtual != nil && c.injectedVirtual(ref)) ||
		c.RuleTree.isVirtual(ref.GroundPrefix())
}

// isVirtual returns true if the ref is virtual (has rules).
func (n *TreeNode) isVirtual(ref Ref) bool {
	node := n
	for i := range ref {
		child := node.Child(ref[i].Value)
		if child == nil {
			return false
		} else if len(child.Values) > 0 || child.External != nil {
			return true
		}
		node = child
	}
	return true
}

func treeNodeFromRef(ref, tail Ref, val any) *TreeNode {
	if len(tail) == 0 {
		node := &TreeNode{
			Children: make(map[Value]*TreeNode),
		}
		attachValueToNode(node, ref, val)
		return node
	}

	depth := len(tail) - 1
	node := &TreeNode{
		Key: tail[depth].Value,
	}
	attachValueToNode(node, ref, val)

	for i := depth - 1; i >= 0; i-- {
		childKey := tail[i+1].Value
		node = &TreeNode{
			Key:      tail[i].Value,
			Children: map[Value]*TreeNode{childKey: node},
			Sorted:   []Value{childKey},
		}
	}
	return node
}

func attachValueToNode(node *TreeNode, ref Ref, val any) {
	if val == nil {
		return
	}
	switch val := val.(type) {
	case *Rule:
		node.Values = append(node.Values, val)
	case ExternalRuleIndex:
		node.External = &ExternalIndex{
			Index: val,
			Ref:   ref,
		}
	}
}

type ruleRef struct {
	ref Ref
	loc *Location
}

// flattenChildren flattens all children's rule refs into a sorted array.
func (n *TreeNode) flattenChildren() []ruleRef {
	return n.flattenMatchingChildren(func(_ *Rule) bool { return true })
}

// flattenChildFunctions is like flattenChildren but only collects functions (rules with args).
func (n *TreeNode) flattenChildFunctions() []ruleRef {
	return n.flattenMatchingChildren(func(r *Rule) bool { return r.isFunction() })
}

func (n *TreeNode) flattenMatchingChildren(f func(*Rule) bool) []ruleRef {
	var ret ruleRefSet
	for _, sub := range n.Children { // we only want the children, so don't use n.DepthFirst() right away
		sub.DepthFirst(func(x *TreeNode) bool {
			for _, rule := range x.Values {
				if f(rule) {
					ret.AddPrefix(ruleRef{ref: rule.Ref(), loc: rule.Loc()})
				}
			}
			return false
		})
	}

	return util.SortedFunc(ret.s, func(a, b ruleRef) int {
		return RefCompare(a.ref, b.ref)
	})
}

// mixedKindsOverlap reports whether a single-value and a multi-value rule can
// define the same document. Rules stored at the same node can't when their refs
// hold different ground terms at some position, like obj[x].y and obj[x].z.
func mixedKindsOverlap(rules []*Rule) bool {
	for i, a := range rules {
		for _, b := range rules[i+1:] {
			if a.Head.RuleKind() != b.Head.RuleKind() && refsOverlap(a.Ref(), b.Ref()) {
				return true
			}
		}
	}
	return false
}

func refsOverlap(a, b Ref) bool {
	for i := range min(len(a), len(b)) {
		if a[i].IsGround() && b[i].IsGround() && !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

func formatConflict(conflicts []ruleRef, rw varRewriter) string {
	s := strings.Builder{}
	s.WriteString(":\n")
	for _, conflict := range conflicts {
		s.WriteString("  rule ")
		s.WriteString(rw(conflict.ref.Copy()).String())
		s.WriteString(" at ")
		s.WriteString(conflict.loc.String())
		s.WriteString("\n")
	}
	return strings.TrimSuffix(s.String(), "\n")
}

// Copy creates a shallow copy of the TreeNode suitable for augmentation.
// Children map is copied recursively. Values slices are initially shared but
// reallocated on modification (e.g., by MergeChild's append operation).
func (n *TreeNode) Copy() *TreeNode {
	if n == nil {
		return nil
	}

	result := &TreeNode{
		Key:      n.Key,
		External: n.External,
		Values:   n.Values,
		Hide:     n.Hide,
		Index:    n.Index,
	}

	if n.Children != nil {
		result.Children = make(map[Value]*TreeNode, len(n.Children))
		for k, v := range n.Children {
			result.Children[k] = v.Copy()
		}
	}

	if n.Sorted != nil {
		result.Sorted = slices.Clone(n.Sorted)
	}

	return result
}

// MergeChild merges another TreeNode into this node's children.
func (n *TreeNode) MergeChild(key Value, other *TreeNode) {
	if other == nil {
		return
	}

	existing := n.Child(key)
	if existing == nil {
		if n.Children == nil {
			n.Children = make(map[Value]*TreeNode)
		}
		n.Children[key] = other
		n.Sorted = append(n.Sorted, key)
		return
	}

	existing.Values = append(existing.Values, other.Values...)

	for childKey, childNode := range other.Children {
		existing.MergeChild(childKey, childNode)
	}
}

// Graph represents the graph of dependencies between rules.
type Graph struct {
	adj    map[util.T]map[util.T]struct{}
	radj   map[util.T]map[util.T]struct{}
	nodes  map[util.T]struct{}
	sorted []util.T

	// dynamic holds, for rules with edges that no ref selects outright, the
	// refs behind those edges. Only recursion errors read it.
	dynamic map[util.T]*dynamicDeps
	causes  map[util.T]map[util.T]*dynamicEdge
}

// dynamicDeps are the refs in a rule that may select rules only through a
// variable term. The rule's AST is rewritten after the graph is built, so
// everything here is worked out on, or copied from, the AST as it was then.
type dynamicDeps struct {
	refs []dynamicRef
}

// dynamicRef is a ref as written, to show in errors, and the ref that selects
// its rules, which narrowing may have made more specific. bound holds the
// variables that may have a value when the ref is evaluated, and origins where
// the ref's variables get theirs.
type dynamicRef struct {
	ref, sel Ref
	at       int
	bound    VarSet
	origins  map[Var]varOrigin
	rules    []*Rule
}

// dynamicEdge is the ref that may select a dependency.
type dynamicEdge = dynamicRef

// ruleDependency is a ref and a rule it selects, while building the graph.
type ruleDependency struct {
	src, sel Ref
	at       int
	bound    VarSet
	rule     *Rule
	static   bool
}

// NewGraph returns a new Graph based on modules. The list function must return
// the rules referred to directly by the ref.
//
// Variable terms in a ref are narrowed to the values they can hold when those
// are known at compile time, so `some root in ["foo", "bar"]; data[root].p` does
// not depend on every rule under data. Only bindings ahead of the ref in the
// body count: a variable the ref reaches first is unbound there, and the ref
// enumerates it. Modules must have been through RewriteLocalVars: without it, a
// comprehension shadowing an outer variable gets narrowed with the outer
// variable's values.
func NewGraph(modules map[string]*Module, list func(Ref) []*Rule) *Graph {
	graph := &Graph{
		adj:    map[util.T]map[util.T]struct{}{},
		radj:   map[util.T]map[util.T]struct{}{},
		nodes:  map[util.T]struct{}{},
		sorted: nil,
	}

	// Reused across rules, so rules without dynamic refs don't allocate.
	var deps []ruleDependency

	// Walk over all rules, add them to graph, and build adjacency lists.
	for _, module := range modules {
		WalkRules(module, func(a *Rule) bool {
			graph.addNode(a)

			deps = deps[:0]
			dynamic := false

			// bound is cached for the expression at index; refs in one
			// expression share it.
			var bound VarSet
			index := -1

			walkRuleDependencies(a, list, func(src, sel Ref, hasVar bool, at int, b *Rule) {
				for node := b; node != nil; node = node.Else {
					graph.addDependency(a, node)
				}

				static := true
				if hasVar {
					if index != at {
						bound, index = varsBefore(a, at), at
					}
					static = refSelectsRule(sel, b, bound, nil)
					dynamic = dynamic || !static
				}
				deps = append(deps, ruleDependency{src: src, sel: sel, at: at, bound: bound, rule: b, static: static})
			})

			if dynamic {
				graph.addDynamic(a, deps)
			}
			return false
		})
	}

	return graph
}

// addDynamic records the refs in u that may select rules only through a
// variable term, leaving out rules another ref selects outright.
func (g *Graph) addDynamic(u util.T, deps []ruleDependency) {
	static := map[*Rule]struct{}{}
	for _, dep := range deps {
		if dep.static {
			static[dep.rule] = struct{}{}
		}
	}

	dd := &dynamicDeps{}
	for _, dep := range deps {
		if _, ok := static[dep.rule]; ok {
			continue
		}

		// A ref's dependencies are consecutive, one run per expansion.
		if n := len(dd.refs); n == 0 || !sameRef(dd.refs[n-1].ref, dep.src) {
			dd.refs = append(dd.refs, dynamicRef{ref: dep.src, sel: dep.sel, at: dep.at, bound: dep.bound})
		}
		last := &dd.refs[len(dd.refs)-1]
		last.rules = append(last.rules, dep.rule)
	}

	// Copied once per ref, after the dependencies are grouped by identity.
	for i := range dd.refs {
		r := &dd.refs[i]
		r.origins = varOrigins(u.(*Rule), r.at, r.sel)
		same := sameRef(r.ref, r.sel)
		r.ref = r.ref.CopyNonGround()
		if same {
			r.sel = r.ref
		} else {
			r.sel = r.sel.CopyNonGround()
		}
	}

	if g.dynamic == nil {
		g.dynamic = map[util.T]*dynamicDeps{}
	}
	g.dynamic[u] = dd
}

// sameRef reports whether a and b are the same ref value, not equal ones.
func sameRef(a, b Ref) bool {
	return len(a) == len(b) && len(a) > 0 && &a[0] == &b[0]
}

// walkRuleDependencies calls f with each ref in rule, as written, the ref
// narrowed if that leaves a single ref (src otherwise), whether src has a
// variable term, the index of the body expression it's in (len(rule.Body) for
// the head, evaluated after the body), and each rule the ref may select. Else
// clauses are rules of their own, so they aren't walked here.
func walkRuleDependencies(rule *Rule, list func(Ref) []*Rule, f func(src, sel Ref, hasVar bool, at int, b *Rule)) {
	// Most rules have no ref with a variable term; don't resolve until one
	// turns up.
	var bindings []varBindingAt
	resolved := false

	// known is cached for the expression at index; refs in one expression
	// share it.
	var known map[Var][]Value
	index := -1

	at := 0
	dependencies := func(src, sel, ref Ref, hasVar bool) {
		for _, b := range list(ref) {
			f(src, sel, hasVar, at, b)
		}
	}

	visit := func(ref Ref) bool {
		if !refHasVarTerm(ref) {
			dependencies(ref, ref, ref, false)
			return false
		}

		if !resolved {
			bindings, resolved = orderedVarBindings(rule.Body), true
		}

		if index != at {
			known, index = knownBefore(bindings, at), at
		}

		if len(known) == 0 {
			dependencies(ref, ref, ref, true)
			return false
		}

		// A variable narrowed to one value selects exactly what that value
		// does; several values may or may not each be reached.
		expanded := expandRefVars(ref, known)
		sel := ref
		if len(expanded) == 1 {
			sel = expanded[0]
		}

		for _, e := range expanded {
			dependencies(ref, sel, e, true)
		}
		return false
	}

	for i, expr := range rule.Body {
		at = i
		WalkRefs(expr, visit)
	}

	at = len(rule.Body)
	WalkRefs(rule.Head, visit)
}

// maxRefExpansion bounds how many concrete refs one ref is narrowed into.
// Larger enumerations fall back to the dynamic lookup.
const maxRefExpansion = 64

// varBindingAt is a variable the body expression at index binds to a finite
// set of constant values.
type varBindingAt struct {
	index  int
	v      Var
	values []Value
}

// orderedVarBindings returns the variables in body that range over a finite set
// of constant values, in body order. Only the top-level body is read, and only
// the first binding per variable: a body is a conjunction, so any one binding
// already over-approximates what the variable can hold.
//
// A binding counts only if what it reads is bound ahead of it, so it is safe
// where it stands and reordering for safety keeps it ahead of everything after
// it. Bindings that chain backwards (`x = xs[_]` before `xs = [...]`) are not
// followed: reordering moves them after refs between the two.
func orderedVarBindings(body Body) []varBindingAt {
	var bindings []varBindingAt
	var known map[Var][]Value

	for i, expr := range body {
		if !expr.IsEquality() || expr.Negated || len(expr.With) > 0 {
			continue
		}

		v, values, ok := varBinding(expr, known)
		if !ok {
			continue
		}
		if _, seen := known[v]; seen {
			continue
		}

		if known == nil {
			known = map[Var][]Value{}
		}
		known[v] = values
		bindings = append(bindings, varBindingAt{index: i, v: v, values: values})
	}

	return bindings
}

// knownBefore returns the values of the variables bound ahead of the body
// expression at index.
func knownBefore(bindings []varBindingAt, index int) map[Var][]Value {
	var known map[Var][]Value

	for _, b := range bindings {
		if b.index >= index {
			break
		}
		if known == nil {
			known = map[Var][]Value{}
		}
		known[b.v] = b.values
	}

	return known
}

// varBinding returns the variable expr unifies with a finite set of constant
// values, if it does.
func varBinding(expr *Expr, known map[Var][]Value) (Var, []Value, bool) {
	lhs, rhs := expr.Operand(0), expr.Operand(1)
	if lhs == nil || rhs == nil {
		return "", nil, false
	}

	if v, ok := lhs.Value.(Var); ok {
		if values, ok := termValues(rhs, known); ok {
			return v, values, true
		}
	}

	if v, ok := rhs.Value.(Var); ok {
		if values, ok := termValues(lhs, known); ok {
			return v, values, true
		}
	}

	return "", nil, false
}

// termValues resolves the constant values term can take. The bool separates
// "cannot resolve" from "provably no value".
func termValues(term *Term, known map[Var][]Value) ([]Value, bool) {
	switch v := term.Value.(type) {
	case Var:
		values, ok := known[v]
		return values, ok
	case Ref:
		return refValues(v, known)
	default:
		if IsConstant(v) {
			return []Value{v}, true
		}
	}

	return nil, false
}

// refValues resolves a ref by indexing into its base one term at a time. A
// constant term selects one member, anything else selects them all.
func refValues(ref Ref, known map[Var][]Value) ([]Value, bool) {
	values, ok := termValues(ref[0], known)
	if !ok {
		return nil, false
	}

	for _, term := range ref[1:] {
		var next []Value

		if IsConstant(term.Value) {
			for _, value := range values {
				if member := NewTerm(value).Get(term); member != nil {
					next = append(next, member.Value)
				}
			}
		} else {
			for _, value := range values {
				members, ok := valueMembers(value)
				if !ok {
					return nil, false
				}
				next = append(next, members...)
			}
		}

		if len(next) > maxRefExpansion {
			return nil, false
		}

		values = next
	}

	return values, true
}

// valueMembers returns every member of a constant collection: array or set
// elements, object values.
func valueMembers(value Value) ([]Value, bool) {
	var (
		foreach func(func(*Term))
		n       int
	)

	switch col := value.(type) {
	case *Array:
		foreach, n = col.Foreach, col.Len()
	case Set:
		foreach, n = col.Foreach, col.Len()
	case Object:
		members := make([]Value, 0, col.Len())
		col.Foreach(func(_, value *Term) {
			members = append(members, value.Value)
		})
		return members, true
	default:
		return nil, false
	}

	members := make([]Value, 0, n)
	foreach(func(elem *Term) {
		members = append(members, elem.Value)
	})

	return members, true
}

// varsBefore returns the variables that may have a value when the body
// expression at index is evaluated: those in rule's head, which a caller or
// query can bind, and in the expressions ahead of it.
func varsBefore(rule *Rule, index int) VarSet {
	vars := NewVarSet()
	add := func(v Var) bool {
		vars.Add(v)
		return false
	}

	WalkVars(rule.Head, add)
	for _, expr := range rule.Body[:min(index, len(rule.Body))] {
		WalkVars(expr, add)
	}

	return vars
}

// refSelectsRule reports whether ref selects rule whatever its variable terms
// hold. A variable not in bound that occurs once in ref has no value when ref
// is evaluated, so it enumerates every child like a wildcard; any other
// variable may or may not select the rule. Variable terms in the rule's own
// ref match anything.
//
// If positions is non-nil, it collects the terms of ref that must equal rule's
// ref for ref to select it.
func refSelectsRule(ref Ref, rule *Rule, bound VarSet, positions *[]int) bool {
	// rule.Ref() without allocating it: this runs for every dependency. Like
	// rule.Ref(), it reads the rule's name, the head's first term, as a string.
	pkg, head := rule.Module.Package.Path, rule.Head.Ref()
	ruleTerm := func(i int) (*Term, bool) {
		if i < len(pkg) {
			return pkg[i], IsConstant(pkg[i].Value)
		}
		if i == len(pkg) {
			return head[0], true
		}
		return head[i-len(pkg)], IsConstant(head[i-len(pkg)].Value)
	}
	equal := func(term *Term, i int) bool {
		rt, _ := ruleTerm(i)
		if name, ok := rt.Value.(Var); ok && i == len(pkg) {
			s, ok := term.Value.(String)
			return ok && string(s) == string(name)
		}
		return term.Equal(rt)
	}

	static := true

	for i := 1; i < min(len(ref), len(pkg)+len(head)); i++ {
		if _, constant := ruleTerm(i); !constant {
			continue
		}

		if v, ok := ref[i].Value.(Var); ok && !bound.Contains(v) && refVarCount(ref, v) == 1 {
			continue
		}

		if IsConstant(ref[i].Value) {
			if !equal(ref[i], i) {
				return false
			}
			continue
		}

		if positions == nil {
			return false
		}
		static = false
		*positions = append(*positions, i)
	}

	return static
}

// refVarCount counts the terms of ref that are v.
func refVarCount(ref Ref, v Var) int {
	n := 0
	for _, t := range ref {
		if x, ok := t.Value.(Var); ok && x == v {
			n++
		}
	}

	return n
}

// refHasVarTerm reports whether any term past the base is non-constant.
func refHasVarTerm(ref Ref) bool {
	for _, term := range ref[1:] {
		if !IsConstant(term.Value) {
			return true
		}
	}

	return false
}

// expandRefVars returns the concrete refs ref can resolve to, replacing each
// variable term whose values are known. Unresolvable terms, and expansions that
// would not pay for themselves, are left as-is, so the result is never narrower
// than what the policy can reference, and never empty. known must be non-empty.
func expandRefVars(ref Ref, known map[Var][]Value) []Ref {
	expanded := []Ref{ref}

	for i := 1; i < len(ref); i++ {
		if IsConstant(ref[i].Value) {
			continue
		}

		values, ok := termValues(ref[i], known)

		// No values means the body cannot be satisfied. Narrowing to zero refs
		// would drop every edge on the strength of this analysis alone.
		if !ok || len(values) == 0 {
			continue
		}

		// Leave this term dynamic rather than discard earlier narrowing.
		if len(expanded)*len(values) > maxRefExpansion {
			continue
		}

		next := make([]Ref, 0, len(expanded)*len(values))
		for _, prefix := range expanded {
			for _, value := range values {
				// Only position i changes, and these refs are never stored.
				cp := slices.Clone(prefix)
				cp[i] = NewTerm(value)
				next = append(next, cp)
			}
		}

		expanded = next
	}

	return expanded
}

// Dependencies returns the set of rules that x depends on.
func (g *Graph) Dependencies(x util.T) map[util.T]struct{} {
	return g.adj[x]
}

// Dependents returns the set of rules that depend on x.
func (g *Graph) Dependents(x util.T) map[util.T]struct{} {
	return g.radj[x]
}

// Sort returns a slice of rules sorted by dependencies. If a cycle is found,
// ok is set to false.
func (g *Graph) Sort() (sorted []util.T, ok bool) {
	if g.sorted != nil {
		return g.sorted, true
	}

	sorter := &graphSort{
		sorted: make([]util.T, 0, len(g.nodes)),
		deps:   g.Dependencies,
		marked: map[util.T]struct{}{},
		temp:   map[util.T]struct{}{},
	}

	nodesList := util.Keys(g.nodes)
	sortGraphNodes(nodesList)

	for _, node := range nodesList {
		if !sorter.Visit(node) {
			return nil, false
		}
	}

	g.sorted = sorter.sorted
	return g.sorted, true
}

func (g *Graph) addDependency(u util.T, v util.T) {

	if _, ok := g.nodes[u]; !ok {
		g.addNode(u)
	}

	if _, ok := g.nodes[v]; !ok {
		g.addNode(v)
	}

	edges, ok := g.adj[u]
	if !ok {
		edges = map[util.T]struct{}{}
		g.adj[u] = edges
	}

	edges[v] = struct{}{}

	edges, ok = g.radj[v]
	if !ok {
		edges = map[util.T]struct{}{}
		g.radj[v] = edges
	}

	edges[u] = struct{}{}
}

// dynamicCauseOf returns the ref that may make u depend on v, or nil if the
// edge is static.
func (g *Graph) dynamicCauseOf(u, v util.T) *dynamicEdge {
	dd, ok := g.dynamic[u]
	if !ok {
		return nil
	}

	causes, ok := g.causes[u]
	if !ok {
		causes = map[util.T]*dynamicEdge{}
		for i := len(dd.refs) - 1; i >= 0; i-- { // first ref wins
			for _, b := range dd.refs[i].rules {
				for node := b; node != nil; node = node.Else {
					causes[node] = &dd.refs[i]
				}
			}
		}
		if g.causes == nil {
			g.causes = map[util.T]map[util.T]*dynamicEdge{}
		}
		g.causes[u] = causes
	}

	return causes[v]
}

// isStatic reports whether every edge along path is static.
func (g *Graph) isStatic(path []util.T) bool {
	for i := 1; i < len(path); i++ {
		if g.dynamicCauseOf(path[i-1], path[i]) != nil {
			return false
		}
	}

	return true
}

func (g *Graph) addNode(n util.T) {
	g.nodes[n] = struct{}{}
}

type graphSort struct {
	sorted []util.T
	deps   func(util.T) map[util.T]struct{}
	marked map[util.T]struct{}
	temp   map[util.T]struct{}
}

// sortGraphNodes orders rule nodes deterministically (by location, then ref)
// so the topological sort, and thus the rule type-checking order, doesn't
// depend on Go's randomized map iteration (issue #3729). Head.Ref is used for
// the tie-break rather than Rule.Ref so nodes with a nil Module don't panic.
func sortGraphNodes(nodes []util.T) {
	slices.SortStableFunc(nodes, func(a, b util.T) int {
		ra, aok := a.(*Rule)
		rb, bok := b.(*Rule)
		if !aok || !bok {
			return 0
		}
		if c := ra.Location.Compare(rb.Location); c != 0 {
			return c
		}
		return ra.Head.Ref().Compare(rb.Head.Ref())
	})
}

func (gs *graphSort) Marked(node util.T) bool {
	_, marked := gs.marked[node]
	return marked
}

func (gs *graphSort) Visit(node util.T) (ok bool) {
	if _, ok := gs.temp[node]; ok {
		return false
	}
	if gs.Marked(node) {
		return true
	}
	gs.temp[node] = struct{}{}
	deps := gs.deps(node)
	depList := make([]util.T, 0, len(deps))
	for other := range deps {
		depList = append(depList, other)
	}
	sortGraphNodes(depList)
	for _, other := range depList {
		if !gs.Visit(other) {
			return false
		}
	}
	gs.marked[node] = struct{}{}
	delete(gs.temp, node)
	gs.sorted = append(gs.sorted, node)
	return true
}

// GraphTraversal is a Traversal that understands the dependency graph
type GraphTraversal struct {
	graph   *Graph
	visited map[util.T]struct{}
}

// NewGraphTraversal returns a Traversal for the dependency graph
func NewGraphTraversal(graph *Graph) *GraphTraversal {
	return &GraphTraversal{
		graph:   graph,
		visited: map[util.T]struct{}{},
	}
}

// Edges lists all dependency connections for a given node
func (g *GraphTraversal) Edges(x util.T) []util.T {
	return util.Keys(g.graph.Dependencies(x))
}

// Visited returns whether a node has been visited, setting a node to visited if not
func (g *GraphTraversal) Visited(u util.T) bool {
	_, ok := g.visited[u]
	g.visited[u] = struct{}{}
	return ok
}

func (g *GraphTraversal) clear(graph *Graph) {
	clear(g.visited)
	g.graph = graph
}

// staticGraphTraversal is a GraphTraversal over static edges only.
type staticGraphTraversal struct {
	*GraphTraversal
}

func (g staticGraphTraversal) Edges(x util.T) []util.T {
	var edges []util.T
	for v := range g.graph.Dependencies(x) {
		if g.graph.dynamicCauseOf(x, v) == nil {
			edges = append(edges, v)
		}
	}

	return edges
}

type unsafePair struct {
	Expr *Expr
	Vars VarSet
}

type unsafeVarLoc struct {
	Var Var
	Loc *Location
}

type unsafeVars map[*Expr]VarSet

func (vs unsafeVars) Add(e *Expr, v Var) {
	if u, ok := vs[e]; ok {
		u[v] = struct{ *Location }{}
	} else {
		vs[e] = VarSet{v: struct{ *Location }{}}
	}
}

func (vs unsafeVars) Set(e *Expr, s VarSet) {
	vs[e] = s
}

func (vs unsafeVars) Update(o unsafeVars) {
	for k, v := range o {
		if _, ok := vs[k]; !ok {
			vs[k] = VarSet{}
		}
		vs[k].Update(v)
	}
}

func (vs unsafeVars) Vars() (result []unsafeVarLoc) {
	locs := map[Var]*Location{}

	// If var appears in multiple sets then pick first by location.
	for expr, vars := range vs {
		for v := range vars {
			if locs[v].Compare(expr.Location) > 0 {
				locs[v] = expr.Location
			}
		}
	}

	for v, loc := range locs {
		result = append(result, unsafeVarLoc{Var: v, Loc: loc})
	}

	return util.SortedFunc(result, func(a, b unsafeVarLoc) int {
		return a.Loc.Compare(b.Loc)
	})
}

func (vs unsafeVars) Slice() (result []unsafePair) {
	for expr, vs := range vs {
		result = append(result, unsafePair{
			Expr: expr,
			Vars: vs,
		})
	}
	return
}

// reorderBodyForSafety returns a copy of the body ordered such that
// left to right evaluation of the body will not encounter unbound variables
// in input positions or negated expressions.
//
// Expressions are added to the re-ordered body as soon as they are considered
// safe. If multiple expressions become safe in the same pass, they are added
// in their original order. This results in minimal re-ordering of the body.
//
// If the body cannot be reordered to ensure safety, the second return value
// contains a mapping of expressions to unsafe variables in those expressions.
func reorderBodyForSafety(builtins map[string]*Builtin, arity func(Ref) int, globals VarSet, body Body) (Body, unsafeVars) {
	params := SafetyCheckVisitorParamsWithArity(arity)

	vis := varVisitorPool.Get().WithParams(params)
	defer varVisitorPool.Put(vis)

	vis.WalkBody(body)

	bodyVars := vis.Vars().Copy()
	safe := bodyVars.Intersect(globals)
	unsafe := make(unsafeVars, len(bodyVars)-len(safe))

	for _, e := range body {
		vis = vis.Clear().WithParams(params)
		vis.Walk(e)
		for v := range vis.Vars() {
			if _, ok := safe[v]; !ok {
				unsafe.Add(e, v)
			}
		}
	}

	reordered := make(Body, 0, len(body))
	output := NewVarSet()

	// Closures only make an expression unsafe through body vars that are not
	// globals. We collect those once per expression, as they don't change while
	// we reorder. When there are none, we skip walking the closures entirely.
	unsVis := varVisitorPool.Get()
	var closed []VarSet
	if local := bodyVars.Diff(globals); len(local) > 0 {
		closed = make([]VarSet, len(body))
		for i, e := range body {
			unsafeVarsInClosures(e, unsVis)
			if vs := unsVis.Vars(); len(vs) > 0 {
				closed[i] = vs.Intersect(local)
			}
			unsVis.Clear()
		}
	}

	// ob holds the outputs of the reordered body that are not safe yet. It
	// only changes when we append to the reordered body, so we compute it on
	// first use and reuse it until then.
	var ob VarSet

	for {
		n := len(reordered)

		for i, e := range body {
			if reordered.Contains(e) {
				continue
			}

			ovs := outputVarsForExpr(e, arity, safe, output, vis)

			// check closures: is this expression closing over variables that
			// haven't been made safe by what's already included in `reordered`?
			var cv VarSet
			if closed != nil {
				cv = closed[i]
			}

			if len(cv) > 0 {
				// ob holds no safe vars, so it can only remove the vars of cv
				// that are not safe yet. When there are none, we skip it.
				var uv VarSet
				if cv.DiffCount(safe) > 0 {
					if ob == nil {
						ob = outputVarsForBody(reordered, arity, safe, vis)
					}
					uv = cv.Diff(ob)
				} else {
					uv = cv.Copy()
				}

				if len(uv) > 0 {
					if uv.Equal(ovs) { // special case "closure-self"
						continue
					}
					// The expression is closing over variables not yet present in reordered body
					unsafe.Set(e, uv)
				}
			}

			for v := range unsafe[e] {
				if ovs.Contains(v) || safe.Contains(v) {
					delete(unsafe[e], v)
				}
			}

			if len(unsafe[e]) == 0 {
				delete(unsafe, e)
				reordered.Append(e)
				safe.Update(ovs) // this expression's outputs are safe
				ob = nil
			}
		}

		if len(reordered) == n { // fixed point, could not add any expr of body
			break
		}
	}

	varVisitorPool.Put(unsVis)

	// Recursively visit closures and perform the safety checks on them.
	// Update the globals at each expression to include the variables that could
	// be closed over.
	xform := newBodySafetyTransformer(builtins, arity)
	xform.gv = NewGenericVisitor(xform.Visit)

	xform.unsafe = unsafe
	xform.globals = globals.Copy()

	vis = vis.WithParams(params)
	vis.vars = xform.globals

	for i, e := range reordered {
		if i > 0 {
			vis.Walk(reordered[i-1])
		}
		xform.current = e
		xform.gv.Walk(e)
	}

	return reordered, unsafe
}

// SafetyCheckVisitorParamsWithArity installs a customVisit hook on top of
// SafetyCheckVisitorParams that promotes vars from inside implicit operand
// bodies of *Not, *LogicalAnd, and *LogicalOr into the visiting set. It
// has two consumers, both of which depend on this promotion:
func SafetyCheckVisitorParamsWithArity(arity func(Ref) int) VarVisitorParams {
	params := SafetyCheckVisitorParams
	params.customVisit = func(vis *VarVisitor, v any) bool {
		return promoteUnsafeOperandBodyVars(arity, vis, v)
	}
	return params
}

func promoteUnsafeOperandBodyVars(arity func(Ref) int, vis *VarVisitor, v any) bool {
	promote := func(body Body) {
		for v := range unsafeImplicitBodyVars(body, arity) {
			vis.Add(v)
		}
	}
	switch n := v.(type) {
	case *Not:
		if !n.ExplicitBody {
			promote(n.Body)
		}
		return true
	case *LogicalAnd:
		if !n.ExplicitLhs {
			promote(n.Lhs)
		}
		if !n.ExplicitRhs {
			promote(n.Rhs)
		}
		return true
	case *LogicalOr:
		if !n.ExplicitLhs {
			promote(n.Lhs)
		}
		if !n.ExplicitRhs {
			promote(n.Rhs)
		}
		return true
	}
	return false
}

// unsafeImplicitBodyVars returns the set of vars from an implicit logical
// operand/not body that are not internally satisfied. The classification
// rule:
//   - single-expr body: every visible var is returned (no consumer is
//     possible within a single expression).
//   - multi-expr body: a var is returned iff it has no binding within the
//     body, OR it appears in exactly one body expr (no separate consumer).
func unsafeImplicitBodyVars(body Body, arity func(Ref) int) VarSet {
	result := NewVarSet()
	if len(body) == 0 {
		return result
	}

	internalVis := varVisitorPool.Get()
	defer varVisitorPool.Put(internalVis)

	// 1. Collect per-expr occurrences.
	occurrences := map[Var][]*Expr{}
	for _, e := range body {
		internalVis.Clear().WithParams(SafetyCheckVisitorParams)
		internalVis.Walk(e)
		for v := range internalVis.Vars() {
			occurrences[v] = append(occurrences[v], e)
		}
	}

	// Single-expr fast path: there is no other expression to consume a
	// binding, so every visible var must come from outside the body.
	if len(body) == 1 {
		for v := range occurrences {
			result.Add(v)
		}
		return result
	}

	// 2. Collect bindings (eq outputs + trailing call-arg outputs). Vars that
	// are not themselves a side of an equality are taken from outside the
	// body; if nothing binds them, step 3 returns them for the enclosing body
	// to bind. This lets `__local1__ = x.y` bind through `x`.
	safe := ReservedVars.Copy()
	for v := range occurrences {
		safe.Add(v)
	}
	for _, e := range body {
		if e.IsEquality() {
			for i := range 2 {
				if v, ok := e.Operand(i).Value.(Var); ok {
					delete(safe, v)
				}
			}
		}
	}

	bindings := map[Var]struct{}{}
	for changed := true; changed; {
		changed = false
		for _, e := range body {
			if !e.IsEquality() {
				continue
			}
			for v := range outputVarsForExprEq(e, safe, nil) {
				if _, ok := bindings[v]; !ok {
					bindings[v] = struct{}{}
					safe.Add(v)
					changed = true
				}
			}
		}
	}

	for _, e := range body {
		terms, ok := e.Terms.([]*Term)
		if !ok || e.IsEquality() {
			continue
		}

		operator, ok := terms[0].Value.(Ref)
		if !ok {
			continue
		}

		ar := arity(operator)
		if ar < 0 {
			continue
		}

		numInputTerms := ar + 1
		if numInputTerms >= len(terms) {
			continue
		}

		internalVis.Clear().WithParams(VarVisitorParams{
			SkipClosures:   true,
			SkipSets:       true,
			SkipObjectKeys: true,
			SkipRefHead:    true,
		})
		internalVis.WalkArgs(terms[numInputTerms:])
		for v := range internalVis.Vars() {
			bindings[v] = struct{}{}
		}
	}

	// 3. Check if each var occurrence is bound by multiple expressions
	for v, exprs := range occurrences {
		if _, bound := bindings[v]; !bound {
			result.Add(v)
		} else if len(exprs) == 1 {
			result.Add(v)
		}
	}
	return result
}

type bodySafetyTransformer struct {
	builtins map[string]*Builtin
	arity    func(Ref) int
	current  *Expr
	globals  VarSet
	unsafe   unsafeVars
	gv       *GenericVisitor
}

func newBodySafetyTransformer(builtins map[string]*Builtin, arity func(Ref) int) *bodySafetyTransformer {
	return &bodySafetyTransformer{
		builtins: builtins,
		arity:    arity,
	}
}

func (xform *bodySafetyTransformer) Visit(x any) bool {
	if xform.gv == nil {
		xform.gv = NewGenericVisitor(xform.Visit)
	}
	switch term := x.(type) {
	case *Term:
		switch x := term.Value.(type) {
		case *object:
			if !x.IsGround() {
				term.Value, _ = x.Map(func(k, v *Term) (*Term, *Term, error) {
					kcpy := k.Copy()
					xform.gv.Walk(kcpy)
					vcpy := v.Copy()
					xform.gv.Walk(vcpy)
					return kcpy, vcpy, nil
				})
			}
			return true
		case *set:
			if !x.IsGround() {
				term.Value, _ = x.Map(func(v *Term) (*Term, error) {
					vcpy := v.Copy()
					xform.gv.Walk(vcpy)
					return vcpy, nil
				})
			}
			return true
		case *ArrayComprehension:
			xform.reorderArrayComprehensionSafety(x)
			return true
		case *ObjectComprehension:
			xform.reorderObjectComprehensionSafety(x)
			return true
		case *SetComprehension:
			xform.reorderSetComprehensionSafety(x)
			return true
		}
	case *Expr:
		switch x := term.Terms.(type) {
		case *Every:
			xform.globals.Update(x.KeyValueVars())
			x.Body = xform.reorderComprehensionSafety(NewVarSet(), x.Body)
			return true
		case *Not:
			x.Body = xform.reorderComprehensionSafety(NewVarSet(), x.Body)
			return true
		case *LogicalAnd:
			x.Lhs = xform.reorderComprehensionSafety(NewVarSet(), x.Lhs)
			x.Rhs = xform.reorderComprehensionSafety(NewVarSet(), x.Rhs)
			return true
		case *LogicalOr:
			x.Lhs = xform.reorderComprehensionSafety(NewVarSet(), x.Lhs)
			x.Rhs = xform.reorderComprehensionSafety(NewVarSet(), x.Rhs)
			return true
		}
	}
	return false
}

func (xform *bodySafetyTransformer) reorderComprehensionSafety(tv VarSet, body Body) Body {
	bv := body.Vars(SafetyCheckVisitorParamsWithArity(xform.arity))
	bv.Update(xform.globals)

	if tv.DiffCount(bv) > 0 {
		uv := tv.Diff(bv)
		for v := range uv {
			xform.unsafe.Add(xform.current, v)
		}
	}

	r, u := reorderBodyForSafety(xform.builtins, xform.arity, xform.globals, body)
	if len(u) == 0 {
		return r
	}

	xform.unsafe.Update(u)
	return body
}

func (xform *bodySafetyTransformer) reorderArrayComprehensionSafety(ac *ArrayComprehension) {
	ac.Body = xform.reorderComprehensionSafety(ac.Term.Vars(), ac.Body)
}

func (xform *bodySafetyTransformer) reorderObjectComprehensionSafety(oc *ObjectComprehension) {
	tv := oc.Key.Vars()
	tv.Update(oc.Value.Vars())
	oc.Body = xform.reorderComprehensionSafety(tv, oc.Body)
}

func (xform *bodySafetyTransformer) reorderSetComprehensionSafety(sc *SetComprehension) {
	sc.Body = xform.reorderComprehensionSafety(sc.Term.Vars(), sc.Body)
}

// unsafeVarsInClosures collects vars that are contained in closures within
// this expression.
func unsafeVarsInClosures(e *Expr, vis *VarVisitor) {
	WalkClosures(e, func(x any) bool {
		switch x := x.(type) {
		case *Every:
			vis.WalkBody(x.Body)
		case *LogicalAnd:
			vis.WalkBody(x.Lhs)
			vis.WalkBody(x.Rhs)
		case *LogicalOr:
			vis.WalkBody(x.Lhs)
			vis.WalkBody(x.Rhs)
		default:
			vis.Walk(x)
		}
		return true
	})
}

// OutputVarsFromBody returns all variables which are the "output" for
// the given body. For safety checks this means that they would be
// made safe by the body.
func OutputVarsFromBody(c *Compiler, body Body, safe VarSet) VarSet {
	return outputVarsForBody(body, c.GetArity, safe, nil)
}

func outputVarsForBody(body Body, arity func(Ref) int, safe VarSet, vis *VarVisitor) VarSet {
	o := safe.Copy()
	output := VarSet{}

	vis = ClearOrNewVarVisitor(vis)

	for _, e := range body {
		o.Update(outputVarsForExpr(e, arity, o, output, vis))
	}
	return o.Diff(safe)
}

// OutputVarsFromExpr returns all variables which are the "output" for
// the given expression. For safety checks this means that they would be
// made safe by the expr.
func OutputVarsFromExpr(c *Compiler, expr *Expr, safe VarSet) VarSet {
	return outputVarsForExpr(expr, c.GetArity, safe, VarSet{}, nil)
}

func outputVarsForExpr(expr *Expr, arity func(Ref) int, safe VarSet, output VarSet, vis *VarVisitor) VarSet {
	// Negated expressions must be safe.
	if expr.IsNegated() {
		return VarSet{}
	}

	if len(expr.With) > 0 {
		// Note: we don't care about not exprs here
		vis = ClearOrNewVarVisitor(vis).WithParams(SafetyCheckVisitorParams)
	}

	// With modifier inputs must be safe.
	for _, with := range expr.With {
		// Note: we don't care about not exprs here
		vis = vis.Clear().WithParams(SafetyCheckVisitorParams)
		vis.Walk(with)
		if vis.Vars().DiffCount(safe) > 0 {
			return VarSet{}
		}
	}

	switch terms := expr.Terms.(type) {
	case *TemplateString:
		// Template-expressions have no output vars
		return VarSet{}
	case *Term:
		return outputVarsForTerms(expr, safe, nil)
	case []*Term:
		if expr.IsEquality() {
			return outputVarsForExprEq(expr, safe, output)
		}

		operator, ok := terms[0].Value.(Ref)
		if !ok {
			return VarSet{}
		}

		ar := arity(operator)
		if ar < 0 {
			return VarSet{}
		}

		return outputVarsForExprCall(expr, ar, safe, terms, vis, output)
	case *Every:
		return outputVarsForTerms(terms.Domain, safe, output)
	case *LogicalAnd, *LogicalOr:
		// and/or expressions do not contribute bindings to the enclosing body.
		return VarSet{}
	default:
		panic("illegal expression")
	}
}

func outputVarsForExprEq(expr *Expr, safe VarSet, output VarSet) VarSet {
	if !validEqAssignArgCount(expr) {
		return safe
	}

	// Clear the shared buffer before use. Callers of outputVarsForExpr reuse the
	// same VarSet across candidate expressions in a single reorderBodyForSafety
	// pass. Without this, leftover bindings from an earlier (not-yet-schedulable)
	// call expression can leak into the unify basis (output is its added layer)
	// and incorrectly mark an equality as grounded. See issue #8302.
	clear(output)

	output = outputVarsForTerms(expr, safe, output)

	// We unify against a view of safe plus output, so the cost doesn't grow
	// with the size of safe.
	basis := safeVarsView{base: safe, added: output}
	if expr.fromAssignment {
		// The LHS of `:=` is a pure output. Excluding it from the safe basis
		// stops the RHS being made safe by unifying backwards through the LHS.
		// See issue #3546. We delete the LHS vars from output and mask them in
		// safe through the view.
		lhs := VarSet{}
		WalkVars(expr.Operand(0), func(v Var) bool {
			lhs.Add(v)
			delete(output, v)
			return false
		})
		basis.excluded = lhs
	}
	output.Update(unifyView(basis, expr.Operand(0), expr.Operand(1)))

	diff := output.Diff(safe)

	clear(output)

	return diff
}

func outputVarsForExprCall(expr *Expr, arity int, safe VarSet, terms []*Term, vis *VarVisitor, output VarSet) VarSet {
	clear(output)

	output = outputVarsForTerms(expr, safe, output)

	numInputTerms := arity + 1
	if numInputTerms >= len(terms) {
		return output
	}

	params := VarVisitorParams{
		SkipClosures:   true,
		SkipSets:       true,
		SkipObjectKeys: true,
		SkipRefHead:    true,
	}

	vis = ClearOrNewVarVisitor(vis).WithParams(params)
	vis.WalkArgs(Args(terms[:numInputTerms]))

	// We return no outputs unless every input var is safe or bound by a ref in
	// expr.
	for v := range vis.Vars() {
		if !safe.Contains(v) && !output.Contains(v) {
			return VarSet{}
		}
	}

	vis = vis.Clear().WithParams(params)
	vis.WalkArgs(Args(terms[numInputTerms:]))
	output.Update(vis.vars)
	return output
}

func outputVarsForTerms(expr any, safe, output VarSet) VarSet {
	if output == nil {
		output = VarSet{}
	}
	WalkTerms(expr, func(x *Term) bool {
		switch r := x.Value.(type) {
		case *SetComprehension, *ArrayComprehension, *ObjectComprehension, *TemplateString:
			return true
		case Ref:
			if !isRefSafe(r, safeVarsView{base: safe}) {
				return true
			}
			if !r.IsGround() {
				// Avoiding r.OutputVars() here as it won't allow reusing the visitor.
				vis := varVisitorPool.Get().WithParams(VarVisitorParams{SkipRefHead: true})
				vis.WalkRef(r)
				output.Update(vis.Vars())
				varVisitorPool.Put(vis)
			}
		}
		return false
	})
	return output
}

type equalityFactory struct {
	gen *localVarGenerator
}

func newEqualityFactory(gen *localVarGenerator) *equalityFactory {
	return &equalityFactory{gen}
}

func (f *equalityFactory) Generate(other *Term) *Expr {
	term := NewTerm(f.gen.Generate()).SetLocation(other.Location)
	expr := Equality.Expr(term, other)
	expr.Generated = true
	expr.Location = other.Location
	return expr
}

type localVarGenerator struct {
	exclude VarSet
	suffix  string
	next    int

	// subjects maps a generated local back to the original term it replaced,
	// so errors can render the original expression (e.g. [1, 2][i] instead of
	// __local0__[i], or p[input.x] instead of p[__local0__]). Populated lazily.
	subjects map[Var]Value

	// dedupedRefs maps an expression to ground refs whose hoisted binding was
	// reused in RewriteDynamicTerms, so CheckTypes still checks each occurrence.
	// Populated lazily and cleared after CheckTypes.
	dedupedRefs map[*Expr][]Ref
}

// recordSubject records that local stands in for value. The value is copied, as
// stages running between the caller and CheckTypes may rewrite it in place: a
// composite subject recorded in RewriteExprTerms, say [x, input.y][i], has its
// dynamic elements hoisted by the later RewriteDynamicTerms stage, which would
// otherwise turn the recorded value into [__local5__, __local6__].
func (l *localVarGenerator) recordSubject(local Var, value *Term) {
	l.putSubject(local, CopyValue(value.Value))
}

// recordSubjectNoCopy records that local stands in for value, aliasing value
// rather than copying it. Only callers in the RewriteDynamicTerms stage may use
// this: only RewriteTestRulesForTracing and CheckRecursion run between that
// stage and CheckTypes, and neither rewrites hoisted terms, so nothing can
// mutate value before the mapping is read. Copying here instead would allocate
// on every hoisted ref of every compile, for a map only read when an error is
// rendered.
func (l *localVarGenerator) recordSubjectNoCopy(local Var, value *Term) {
	l.putSubject(local, value.Value)
}

func (l *localVarGenerator) putSubject(local Var, value Value) {
	if l.subjects == nil {
		l.subjects = map[Var]Value{}
	}
	l.subjects[local] = value
}

func (l *localVarGenerator) recordDedupedRef(expr *Expr, ref Ref) {
	if l.dedupedRefs == nil {
		l.dedupedRefs = map[*Expr][]Ref{}
	}
	l.dedupedRefs[expr] = append(l.dedupedRefs[expr], ref)
}

func newLocalVarGeneratorForModuleSet(sorted []string, modules map[string]*Module) *localVarGenerator {
	vis := &VarVisitor{vars: NewVarSetOfSize(len(sorted) * 8)}
	for _, key := range sorted {
		vis.Walk(modules[key])
	}
	return &localVarGenerator{exclude: vis.vars, suffix: LocalVarPrefix}
}

func newLocalVarGenerator(suffix string, node Body) *localVarGenerator {
	vis := NewVarVisitor()
	vis.WalkBody(node)
	return &localVarGenerator{exclude: vis.vars, suffix: LocalVarPrefix + suffix}
}

func (l *localVarGenerator) Generate() Var {
	buf := make([]byte, 0, len(l.suffix)+util.NumDigitsInt(l.next)+2)
	for {
		buf = append(util.AppendInt(append(buf, l.suffix...), l.next), "__"...)
		result := Var(util.ByteSliceToString(buf))
		l.next++
		if !l.exclude.Contains(result) {
			return result
		}

		buf = buf[:0]
	}
}

func storeGlobals(pkg *Package, rules []Ref, imports []*Import, globals map[Var]*usedRef) {
	for _, ref := range rules {
		v := ref[0].Value.(Var)
		if _, ok := globals[v]; ok {
			continue
		}
		globals[v] = &usedRef{ref: pkg.Path.Append(StringTerm(string(v)))}
	}

	for _, imp := range imports {
		path := imp.Path.Value.(Ref)
		if FutureRootDocument.Equal(path[0]) || RegoRootDocument.Equal(path[0]) {
			continue
		}
		globals[imp.Name()] = &usedRef{ref: path}
	}
}

func getGlobals(pkg *Package, rules []Ref, imports []*Import) map[Var]*usedRef {
	globals := make(map[Var]*usedRef, len(rules)+len(imports))
	storeGlobals(pkg, rules, imports, globals)

	return globals
}

func requiresEval(x *Term) bool {
	if x == nil {
		return false
	}
	return ContainsRefs(x) || ContainsComprehensions(x)
}

func refNeedsResolve(globals map[Var]*usedRef, ignore *declaredVarStack, ref Ref) bool {
	if head, ok := ref[0].Value.(Var); ok {
		if _, ok := globals[head]; ok && !ignore.Contains(head) {
			return true
		}
		for _, term := range ref[1:] {
			if !IsScalar(term.Value) {
				return true
			}
		}
	} else {
		return true
	}
	return false
}

func resolveRef(globals map[Var]*usedRef, ignore *declaredVarStack, ref Ref) Ref {
	r := make(Ref, 0, len(ref))
	for i, x := range ref {
		switch v := x.Value.(type) {
		case Var:
			if g, ok := globals[v]; ok && !ignore.Contains(v) {
				cpy := g.ref.CopyNonGround()
				for i := range cpy {
					cpy[i].SetLocation(x.Location)
				}
				if i == 0 {
					r = cpy
				} else {
					r = append(r, NewTerm(cpy).SetLocation(x.Location))
				}
				g.used = true
			} else {
				r = append(r, x)
			}
		case Ref, *Array, Object, Set, *ArrayComprehension, *SetComprehension, *ObjectComprehension, Call:
			r = append(r, resolveRefsInTerm(globals, ignore, x))
		default:
			r = append(r, x)
		}
	}

	return r
}

type usedRef struct {
	ref  Ref
	used bool
}

func resolveRefsInRule(globals map[Var]*usedRef, rule *Rule) error {
	if isConstantRule(rule) {
		return nil
	}

	vars := NewVarSet()
	var vis *GenericVisitor
	var err error

	// Walk args to collect vars and transform body so that callers can shadow
	// root documents.
	vis = NewGenericVisitor(func(x any) bool {
		if err != nil {
			return true
		}
		switch x := x.(type) {
		case Var:
			vars.Add(x)

		// Object keys cannot be pattern matched so only walk values.
		case *object:
			x.Foreach(func(_, v *Term) {
				vis.Walk(v)
			})

		// Skip terms that could contain vars that cannot be pattern matched.
		case Set, *ArrayComprehension, *SetComprehension, *ObjectComprehension, Call:
			return true

		case *Term:
			if TermValueIs[Ref](x) && RootDocumentRefs.Contains(x) {
				// We could support args named input, data, etc. however
				// this would require rewriting terms in the head and body.
				// Preventing root document shadowing is simpler, and
				// arguably, will prevent confusing names from being used.
				// NOTE: this check is also performed as part of strict-mode in
				// checkRootDocumentOverrides.
				err = fmt.Errorf("args must not shadow %v (use a different variable name)", x)
				return true
			}
		}
		return false
	})
	vis.Walk(rule.Head.Args)

	if err != nil {
		return err
	}

	ignore := &declaredVarStack{}
	ignore.Push(vars, declaredBodyVars(rule.Body))

	ref := rule.Head.Ref()
	for i := 1; i < len(ref); i++ {
		ref[i] = resolveRefsInTerm(globals, ignore, ref[i])
	}
	if rule.Head.Key != nil {
		rule.Head.Key = resolveRefsInTerm(globals, ignore, rule.Head.Key)
	}

	if rule.Head.Value != nil {
		rule.Head.Value = resolveRefsInTerm(globals, ignore, rule.Head.Value)
	}

	rule.Body = resolveRefsInBody(globals, ignore, rule.Body)
	return nil
}

func resolveRefsInBody(globals map[Var]*usedRef, ignore *declaredVarStack, body Body) Body {
	if isEmptyBody(body) {
		return body
	}

	r := make([]*Expr, 0, len(body))
	for _, expr := range body {
		r = append(r, resolveRefsInExpr(globals, ignore, expr))
	}
	return r
}

func resolveRefsInExpr(globals map[Var]*usedRef, ignore *declaredVarStack, expr *Expr) *Expr {
	switch ts := expr.Terms.(type) {
	case *Term:
		if resolved := resolveRefsInTerm(globals, ignore, ts); resolved != ts {
			cpy := *expr
			cpy.Terms = resolved
			return resolveRefsInWith(globals, ignore, &cpy)
		}
	case []*Term:
		if terms, changed := resolveRefsInTermSlice(globals, ignore, ts); changed {
			cpy := *expr
			cpy.Terms = terms
			return resolveRefsInWith(globals, ignore, &cpy)
		}
	case *SomeDecl:
		if val, ok := ts.Symbols[0].Value.(Call); ok {
			if terms, changed := resolveRefsInTermSlice(globals, ignore, val); changed {
				cpy := *expr
				cpy.Terms = &SomeDecl{
					Symbols:  []*Term{CallTerm(terms...)},
					Location: ts.Location,
				}
				return resolveRefsInWith(globals, ignore, &cpy)
			}
		}
	case *Every:
		cpy := *expr
		vis := varVisitorPool.Get()
		if ts.Key != nil {
			vis.Walk(ts.Key)
		}
		vis.Walk(ts.Value)
		ignore.Push(vis.Vars())
		cpy.Terms = &Every{
			Key:    ts.Key.Copy(),   // TODO(sr): do more?
			Value:  ts.Value.Copy(), // TODO(sr): do more?
			Domain: resolveRefsInTerm(globals, ignore, ts.Domain),
			Body:   resolveRefsInBody(globals, ignore, ts.Body),
		}
		ignore.Pop()
		varVisitorPool.Put(vis)
		return resolveRefsInWith(globals, ignore, &cpy)
	case *Not:
		cpy := *expr
		cpy.Terms = &Not{
			Body:         resolveRefsInBody(globals, ignore, ts.Body),
			ExplicitBody: ts.ExplicitBody,
			Location:     ts.Location,
		}
		return resolveRefsInWith(globals, ignore, &cpy)
	case *LogicalAnd:
		cpy := *expr
		cpy.Terms = &LogicalAnd{
			Lhs:         resolveRefsInBody(globals, ignore, ts.Lhs),
			Rhs:         resolveRefsInBody(globals, ignore, ts.Rhs),
			ExplicitLhs: ts.ExplicitLhs,
			ExplicitRhs: ts.ExplicitRhs,
			Location:    ts.Location,
		}
		return resolveRefsInWith(globals, ignore, &cpy)
	case *LogicalOr:
		cpy := *expr
		cpy.Terms = &LogicalOr{
			Lhs:         resolveRefsInBody(globals, ignore, ts.Lhs),
			Rhs:         resolveRefsInBody(globals, ignore, ts.Rhs),
			ExplicitLhs: ts.ExplicitLhs,
			ExplicitRhs: ts.ExplicitRhs,
			Location:    ts.Location,
		}
		return resolveRefsInWith(globals, ignore, &cpy)
	}
	return resolveRefsInWith(globals, ignore, expr)
}

func resolveRefsInWith(globals map[Var]*usedRef, ignore *declaredVarStack, expr *Expr) *Expr {
	if len(expr.With) == 0 {
		return expr
	}

	cpy := *expr
	for _, w := range cpy.With {
		w.Target = resolveRefsInTerm(globals, ignore, w.Target)
		w.Value = resolveRefsInTerm(globals, ignore, w.Value)
	}
	return &cpy
}

func resolveRefsInTerm(globals map[Var]*usedRef, ignore *declaredVarStack, term *Term) *Term {
	switch v := term.Value.(type) {
	case Var:
		if g, ok := globals[v]; ok && !ignore.Contains(v) {
			cpy := g.ref.CopyNonGround()
			for i := range cpy {
				cpy[i].SetLocation(term.Location)
			}
			g.used = true
			return NewTerm(cpy).SetLocation(term.Location)
		}
	case Ref:
		if !refNeedsResolve(globals, ignore, v) {
			return term
		}
		cpy := *term
		cpy.Value = resolveRef(globals, ignore, v)
		return &cpy
	case *object:
		cpy := *term
		cpy.Value, _ = v.Map(func(k, v *Term) (*Term, *Term, error) {
			k = resolveRefsInTerm(globals, ignore, k)
			v = resolveRefsInTerm(globals, ignore, v)
			return k, v, nil
		})
		return &cpy
	case *Array:
		if elems, changed := resolveRefsInTermSlice(globals, ignore, v.elems); changed {
			cpy := *term
			cpy.Value = NewArray(elems...)
			return &cpy
		}
	case Call:
		if elems, changed := resolveRefsInTermSlice(globals, ignore, v); changed {
			cpy := *term
			cpy.Value = Call(elems)
			return &cpy
		}
	case *set:
		if elems, changed := resolveRefsInTermSlice(globals, ignore, v.Slice()); changed {
			cpy := *term
			cpy.Value = NewSet(elems...)
			return &cpy
		}
	case *ArrayComprehension:
		ignore.Push(declaredBodyVars(v.Body))
		cpy := *term
		cpy.Value = &ArrayComprehension{
			Term: resolveRefsInTerm(globals, ignore, v.Term),
			Body: resolveRefsInBody(globals, ignore, v.Body),
		}
		ignore.Pop()
		return &cpy
	case *ObjectComprehension:
		ignore.Push(declaredBodyVars(v.Body))
		cpy := *term
		cpy.Value = &ObjectComprehension{
			Key:   resolveRefsInTerm(globals, ignore, v.Key),
			Value: resolveRefsInTerm(globals, ignore, v.Value),
			Body:  resolveRefsInBody(globals, ignore, v.Body),
		}
		ignore.Pop()
		return &cpy
	case *SetComprehension:
		ignore.Push(declaredBodyVars(v.Body))
		cpy := *term
		cpy.Value = &SetComprehension{
			Term: resolveRefsInTerm(globals, ignore, v.Term),
			Body: resolveRefsInBody(globals, ignore, v.Body),
		}
		ignore.Pop()
		return &cpy
	case *TemplateString:
		ts := &TemplateString{}
		if len(v.Parts) > 0 {
			ts.Parts = make([]Node, 0, len(v.Parts))
		}
		for _, p := range v.Parts {
			if expr, ok := p.(*Expr); ok {
				ts.Parts = append(ts.Parts, resolveRefsInExpr(globals, ignore, expr))
			} else {
				ts.Parts = append(ts.Parts, p)
			}
		}
		cpy := *term
		cpy.Value = ts
		return &cpy
	}
	return term
}

func resolveRefsInTermSlice(globals map[Var]*usedRef, ignore *declaredVarStack, terms []*Term) ([]*Term, bool) {
	for i := range terms {
		if resolved := resolveRefsInTerm(globals, ignore, terms[i]); resolved != terms[i] {
			cpy := make([]*Term, len(terms))
			copy(cpy, terms[:i])
			cpy[i] = resolved

			for j := i + 1; j < len(terms); j++ {
				cpy[j] = resolveRefsInTerm(globals, ignore, terms[j])
			}

			return cpy, true
		}
	}

	return terms, false
}

type declaredVarStack []VarSet

func (s declaredVarStack) Contains(v Var) bool {
	for _, v0 := range slices.Backward(s) {
		if _, ok := v0[v]; ok {
			return ok
		}
	}
	return false
}

func (s *declaredVarStack) Push(vs ...VarSet) {
	*s = append(*s, vs...)
}

func (s *declaredVarStack) Pop() {
	curr := *s
	*s = curr[:len(curr)-1]
}

func declaredBodyVars(body Body) VarSet {
	vars := NewVarSet()
	for _, e := range body {
		vars = declaredVars(e, vars)
	}
	return vars
}

func declaredVars(x any, vars VarSet) VarSet {
	if vars == nil {
		vars = NewVarSet()
	}
	vis := NewGenericVisitor(func(x any) bool {
		switch x := x.(type) {
		case *Expr:
			if x.IsAssignment() && validEqAssignArgCount(x) {
				lhs := x.Operand(0)
				if v, ok := lhs.Value.(Var); ok {
					vars.Add(v)
				} else {
					WalkVars(lhs, func(v Var) bool {
						vars.Add(v)
						return false
					})
				}
			} else if decl, ok := x.Terms.(*SomeDecl); ok {
				for i := range decl.Symbols {
					switch val := decl.Symbols[i].Value.(type) {
					case Var:
						vars.Add(val)
					case Call:
						args := val[1:]
						if len(args) == 3 { // some x, y in xs
							WalkVars(args[1], func(v Var) bool {
								vars.Add(v)
								return false
							})
						}
						// some x in xs
						WalkVars(args[0], func(v Var) bool {
							vars.Add(v)
							return false
						})
					}
				}
			}
		case *ArrayComprehension, *SetComprehension, *ObjectComprehension:
			return true
		}
		return false
	})
	vis.Walk(x)
	return vars
}

// rewriteComprehensionTerms will rewrite comprehensions so that the term part
// is bound to a variable in the body. This allows any type of term to be used
// in the term part (even if the term requires evaluation.)
//
// For instance, given the following comprehension:
//
// [x[0] | x = y[_]; y = [1,2,3]]
//
// The comprehension would be rewritten as:
//
// [__local0__ | x = y[_]; y = [1,2,3]; __local0__ = x[0]]
func rewriteComprehensionTerms(f *equalityFactory, node any) (any, error) {
	return TransformComprehensions(node, func(x any) (Value, error) {
		switch x := x.(type) {
		case *ArrayComprehension:
			if requiresEval(x.Term) {
				expr := f.Generate(x.Term)
				x.Term = expr.Operand(0)
				x.Body = appendToBody(x.Body, expr)
			}
			return x, nil
		case *SetComprehension:
			if requiresEval(x.Term) {
				expr := f.Generate(x.Term)
				x.Term = expr.Operand(0)
				x.Body = appendToBody(x.Body, expr)
			}
			return x, nil
		case *ObjectComprehension:
			if requiresEval(x.Key) {
				expr := f.Generate(x.Key)
				x.Key = expr.Operand(0)
				x.Body = appendToBody(x.Body, expr)
			}
			if requiresEval(x.Value) {
				expr := f.Generate(x.Value)
				x.Value = expr.Operand(0)
				x.Body = appendToBody(x.Body, expr)
			}
			return x, nil
		}
		panic("illegal type")
	})
}

// rewriteEquals will rewrite exprs under x as unification calls instead of ==
// calls. For example:
//
// data.foo == data.bar is rewritten as data.foo = data.bar
//
// This stage should only run the safety check (since == is a built-in with no
// outputs, so the inputs must not be marked as safe.)
//
// This stage is not executed by the query compiler by default because when
// callers specify == instead of = they expect to receive a true/false/undefined
// result back whereas with = the result is only ever true/undefined. For
// partial evaluation cases we do want to rewrite == to = to simplify the
// result.
func rewriteEquals(x any) (modified bool) {
	WalkExprs(x, func(x *Expr) bool {
		if x.IsCall() {
			if Interned.Refs.Equal.Equal(x.OperatorTerm().Value) && len(x.Operands()) == 2 {
				modified = true
				x.Terms.([]*Term)[0].Value = Interned.Refs.Equality
			}
		}
		return false
	})
	return modified
}

func rewriteTestEqualities(f *equalityFactory, body Body) Body {
	result := make(Body, 0, len(body))
	for _, expr := range body {
		// We can't rewrite negated expressions; if the extracted term is undefined, evaluation would fail before
		// reaching the negation check.
		if !expr.Negated && !expr.Generated {
			switch {
			case expr.IsEquality():
				terms := expr.Terms.([]*Term)
				result, terms[1] = rewriteDynamicsShallow(expr, f, terms[1], result)
				result, terms[2] = rewriteDynamicsShallow(expr, f, terms[2], result)
			case expr.IsEvery():
				// We rewrite equalities inside of every-bodies as a fail here will be the cause of the test-rule fail.
				// Failures inside other expressions with closures, such as comprehensions, won't cause the test-rule to
				// fail, so we skip those.
				every := expr.Terms.(*Every)
				every.Body = rewriteTestEqualities(f, every.Body)
			}
		}
		result = appendToBody(result, expr)
	}
	return result
}

func rewriteDynamicsShallow(original *Expr, f *equalityFactory, term *Term, result Body) (Body, *Term) {
	switch term.Value.(type) {
	case Ref, *ArrayComprehension, *SetComprehension, *ObjectComprehension:
		generated := f.Generate(term)
		generated.With = original.With
		result.Append(generated)
		connectGeneratedExprs(original, generated)
		return result, result[len(result)-1].Operand(0)
	}
	return result, term
}

type dynamicRefEntry struct {
	hash  int
	ref   Ref
	local Var
}

type dynamicRefCache struct {
	// Keep small bodies on the stack. Appending to a slice backed by
	// inline would cause the backing array to escape.
	inline   [4]dynamicRefEntry
	n        int
	overflow []dynamicRefEntry
}

func (c *dynamicRefCache) lookup(ref Ref, hash int) (Var, bool) {
	for _, entry := range c.inline[:c.n] {
		if entry.hash == hash && entry.ref.Equal(ref) {
			return entry.local, true
		}
	}
	for _, entry := range c.overflow {
		if entry.hash == hash && entry.ref.Equal(ref) {
			return entry.local, true
		}
	}
	return "", false
}

func (c *dynamicRefCache) add(ref Ref, hash int, local Var) {
	entry := dynamicRefEntry{hash: hash, ref: ref, local: local}
	if c.n < len(c.inline) {
		c.inline[c.n] = entry
		c.n++
		return
	}
	c.overflow = append(c.overflow, entry)
}

// rewriteDynamics will rewrite the body so that dynamic terms (i.e., refs and
// comprehensions) are bound to vars earlier in the query. This translation
// results in eager evaluation.
//
// For instance, given the following query:
//
// foo(data.bar) = 1
//
// The rewritten version will be:
//
// __local0__ = data.bar; foo(__local0__) = 1
func rewriteDynamics(f *equalityFactory, body Body) Body {
	cache := &dynamicRefCache{}
	result := make(Body, 0, len(body))
	for _, expr := range body {
		switch {
		case expr.IsEquality():
			result = rewriteDynamicsEqExpr(f, cache, expr, result)
		case expr.IsCall():
			result = rewriteDynamicsCallExpr(f, cache, expr, result)
		case expr.IsEvery():
			result = rewriteDynamicsEveryExpr(f, cache, expr, result)
		case expr.IsNot():
			result = rewriteDynamicsNotExpr(f, expr, result)
		case expr.IsAnd(), expr.IsOr():
			result = rewriteDynamicsLogicalExpr(f, expr, result)
		default:
			result = rewriteDynamicsTermExpr(f, cache, expr, result)
		}
	}
	return result
}

func rewriteDynamicsEqExpr(f *equalityFactory, cache *dynamicRefCache, expr *Expr, result Body) Body {
	if !validEqAssignArgCount(expr) {
		return appendToBody(result, expr)
	}
	terms := expr.Terms.([]*Term)
	result, terms[1] = rewriteDynamicsInTerm(expr, f, cache, terms[1], result)
	result, terms[2] = rewriteDynamicsInTerm(expr, f, cache, terms[2], result)
	result.Append(expr)
	return result
}

func rewriteDynamicsCallExpr(f *equalityFactory, cache *dynamicRefCache, expr *Expr, result Body) Body {
	terms := expr.Terms.([]*Term)
	for i := 1; i < len(terms); i++ {
		if isRewriteLeaf(terms[i]) {
			continue
		}
		result, terms[i] = rewriteDynamicsOne(expr, f, cache, terms[i], result)
	}
	result.Append(expr)
	return result
}

func rewriteDynamicsEveryExpr(f *equalityFactory, cache *dynamicRefCache, expr *Expr, result Body) Body {
	ev := expr.Terms.(*Every)
	result, ev.Domain = rewriteDynamicsOne(expr, f, cache, ev.Domain, result)
	ev.Body = rewriteDynamics(f, ev.Body)
	result.Append(expr)
	return result
}

func rewriteDynamicsNotExpr(f *equalityFactory, expr *Expr, result Body) Body {
	n := expr.Terms.(*Not)
	n.Body = rewriteDynamics(f, n.Body)
	result.Append(expr)
	return result
}

func rewriteDynamicsLogicalExpr(f *equalityFactory, expr *Expr, result Body) Body {
	switch t := expr.Terms.(type) {
	case *LogicalAnd:
		t.Lhs = rewriteDynamics(f, t.Lhs)
		t.Rhs = rewriteDynamics(f, t.Rhs)
	case *LogicalOr:
		t.Lhs = rewriteDynamics(f, t.Lhs)
		t.Rhs = rewriteDynamics(f, t.Rhs)
	}
	result.Append(expr)
	return result
}

func rewriteDynamicsTermExpr(f *equalityFactory, cache *dynamicRefCache, expr *Expr, result Body) Body {
	term := expr.Terms.(*Term)
	result, expr.Terms = rewriteDynamicsInTerm(expr, f, cache, term, result)
	result.Append(expr)
	return result
}

func rewriteDynamicsInTerm(original *Expr, f *equalityFactory, cache *dynamicRefCache, term *Term, result Body) (Body, *Term) {
	switch v := term.Value.(type) {
	case Ref:
		for i := 1; i < len(v); i++ {
			result, v[i] = rewriteDynamicsOne(original, f, cache, v[i], result)
		}
	case *ArrayComprehension:
		v.Body = rewriteDynamics(f, v.Body)
	case *SetComprehension:
		v.Body = rewriteDynamics(f, v.Body)
	case *ObjectComprehension:
		v.Body = rewriteDynamics(f, v.Body)
	case *Not:
		v.Body = rewriteDynamics(f, v.Body)
	default:
		result, term = rewriteDynamicsOne(original, f, cache, term, result)
	}
	return result, term
}

// Variables and scalars need neither recursive rewriting nor a write back.
func isRewriteLeaf(term *Term) bool {
	switch term.Value.(type) {
	case Var, String, Number, Boolean, Null:
		return true
	}
	return false
}

func rewriteDynamicsOne(original *Expr, f *equalityFactory, cache *dynamicRefCache, term *Term, result Body) (Body, *Term) {
	switch v := term.Value.(type) {
	case Ref:
		for i := 1; i < len(v); i++ {
			if isRewriteLeaf(v[i]) {
				continue
			}
			result, v[i] = rewriteDynamicsOne(original, f, cache, v[i], result)
		}
		canCache := len(original.With) == 0 && !original.Negated && len(v) > 0
		var refHash int
		if canCache {
			head, ok := v[0].Value.(Var)
			canCache = ok && isRootDocument(head) && v.IsGround()
		}
		if canCache {
			refHash = v.Hash()
			if local, ok := cache.lookup(v, refHash); ok {
				f.gen.recordDedupedRef(original, v)
				return result, VarTerm(string(local)).SetLocation(term.Location)
			}
		}
		generated := f.Generate(term)
		generated.With = original.With
		result.Append(generated)
		connectGeneratedExprs(original, generated)
		local := generated.Operand(0).Value.(Var)
		f.gen.recordSubjectNoCopy(local, term)
		if canCache {
			cache.add(v, refHash, local)
		}
		return result, result[len(result)-1].Operand(0)
	case *Array:
		for i := range v.Len() {
			var t *Term
			result, t = rewriteDynamicsOne(original, f, cache, v.Elem(i), result)
			v.set(i, t)
		}
		return result, term
	case *object:
		pairs := make([][2]*Term, v.Len())
		for j, elem := range v.sortedKeys() {
			var key, value *Term
			result, key = rewriteDynamicsOne(original, f, cache, elem.key, result)
			result, value = rewriteDynamicsOne(original, f, cache, elem.value, result)
			pairs[j] = [2]*Term{key, value}
		}
		return result, ObjectTerm(pairs...).SetLocation(term.Location)
	case Set:
		terms := make([]*Term, 0, v.Len())
		for _, term := range v.Slice() {
			var rw *Term
			result, rw = rewriteDynamicsOne(original, f, cache, term, result)
			terms = append(terms, rw)
		}
		return result, SetTerm(terms...).SetLocation(term.Location)
	case *ArrayComprehension:
		var extra *Expr
		v.Body, extra = rewriteDynamicsComprehensionBody(original, f, v.Body, term)
		result.Append(extra)
		connectGeneratedExprs(original, extra)
		f.gen.recordSubjectNoCopy(extra.Operand(0).Value.(Var), term)
		return result, result[len(result)-1].Operand(0)
	case *SetComprehension:
		var extra *Expr
		v.Body, extra = rewriteDynamicsComprehensionBody(original, f, v.Body, term)
		result.Append(extra)
		connectGeneratedExprs(original, extra)
		f.gen.recordSubjectNoCopy(extra.Operand(0).Value.(Var), term)
		return result, result[len(result)-1].Operand(0)
	case *ObjectComprehension:
		var extra *Expr
		v.Body, extra = rewriteDynamicsComprehensionBody(original, f, v.Body, term)
		result.Append(extra)
		connectGeneratedExprs(original, extra)
		f.gen.recordSubjectNoCopy(extra.Operand(0).Value.(Var), term)
		return result, result[len(result)-1].Operand(0)
	}
	return result, term
}

func rewriteDynamicsComprehensionBody(original *Expr, f *equalityFactory, body Body, term *Term) (Body, *Expr) {
	body = rewriteDynamics(f, body)
	generated := f.Generate(term)
	generated.With = original.With
	return body, generated
}

func rewriteExprTermsInHead(gen *localVarGenerator, rule *Rule) {
	for i := range rule.Head.Args {
		support, output := expandExprTerm(gen, rule.Head.Args[i])
		rule.Body = appendToBody(rule.Body, support...)
		rule.Head.Args[i] = output
	}
	if rule.Head.Key != nil {
		support, output := expandExprTerm(gen, rule.Head.Key)
		rule.Body = appendToBody(rule.Body, support...)
		rule.Head.Key = output
	}
	if rule.Head.Value != nil {
		support, output := expandExprTerm(gen, rule.Head.Value)
		rule.Body = appendToBody(rule.Body, support...)
		rule.Head.Value = output
	}
}

// isEmptyBody true for a rule like `pi := 3.14 if { true }`
func isEmptyBody(body Body) bool {
	if len(body) == 1 {
		term, ok := body[0].Terms.(*Term)
		return ok && body[0].With == nil && !body[0].Negated && Boolean(true).Equal(term.Value)
	}

	return len(body) == 0
}

func isConstantTerm(term *Term) bool {
	if term == nil {
		return true
	}
	switch term.Value.(type) {
	case String, Number, Boolean, Null:
		return true
		// case *Array, *object, *set:
		// 	return false v.IsGround()
	}
	return false
}

func isConstantRule(rule *Rule) bool {
	return isEmptyBody(rule.Body) &&
		(rule.Head.Key == nil || isConstantTerm(rule.Head.Key)) &&
		(rule.Head.Value == nil || isConstantTerm(rule.Head.Value)) &&
		(len(rule.Head.Reference) <= 1 || util.Every(rule.Head.Reference[1:], isConstantTerm)) &&
		(len(rule.Head.Args) == 0 || util.Every(rule.Head.Args, isConstantTerm))
}

// appendToBody inlines Body.Append and adds additional logic for
// replacing a single 'true' expression (i.e an empty body) with
// the first expression to be appended, while appending the rest
// of the expressions as normal. Additionally accepts multiple
// expressions to append, which potentially reduces allocations
// in larger appends.
func appendToBody(body Body, exprs ...*Expr) Body {
	if len(exprs) == 0 {
		return body
	}

	blen := len(body)
	if blen == 1 && isEmptyBody(body) {
		// body will no longer be empty, so instead of appending,
		// replace the 'true' expression with the new expression.
		exprs[0].Index = 0
		body[0], exprs = exprs[0], exprs[1:]
	}
	for i, expr := range exprs {
		expr.Index = blen + i
	}

	return append(body, exprs...)
}

func rewriteExprTermsInBody(gen *localVarGenerator, body Body) Body {
	if isEmptyBody(body) {
		return body
	}
	cpy := make(Body, 0, len(body))
	for i := range body {
		for _, expr := range expandExpr(gen, body[i]) {
			cpy.Append(expr)
		}
	}
	return cpy
}

func expandExpr(gen *localVarGenerator, expr *Expr) (result []*Expr) {
	for i := range expr.With {
		extras, value := expandExprTerm(gen, expr.With[i].Value)
		expr.With[i].Value = value
		result = append(result, extras...)
	}
	switch terms := expr.Terms.(type) {
	case *Term:
		extras, term := expandExprTerm(gen, terms)
		if len(expr.With) > 0 {
			for i := range extras {
				extras[i].With = expr.With
			}
		}
		expr.Terms = term
		result = append(append(result, extras...), expr)
	case []*Term:
		for i := 1; i < len(terms); i++ {
			var extras []*Expr
			extras, terms[i] = expandExprTerm(gen, terms[i])
			connectGeneratedExprs(expr, extras...)
			if len(expr.With) > 0 {
				for i := range extras {
					extras[i].With = expr.With
				}
			}
			result = append(result, extras...)
		}
		result = append(result, expr)
	case *Every:
		var extras []*Expr

		term := NewTerm(gen.Generate()).SetLocation(terms.Domain.Location)
		eq := Equality.Expr(term, terms.Domain).SetLocation(terms.Domain.Location)
		eq.Generated = true
		eq.With = expr.With
		extras = expandExpr(gen, eq)
		terms.Domain = term

		terms.Body = rewriteExprTermsInBody(gen, terms.Body)
		result = append(result, extras...)
		result = append(result, expr)
	case *Not:
		terms.Body = rewriteExprTermsInBody(gen, terms.Body)
		result = append(result, expr)
	case *LogicalAnd:
		terms.Lhs = rewriteExprTermsInBody(gen, terms.Lhs)
		terms.Rhs = rewriteExprTermsInBody(gen, terms.Rhs)
		result = append(result, expr)
	case *LogicalOr:
		terms.Lhs = rewriteExprTermsInBody(gen, terms.Lhs)
		terms.Rhs = rewriteExprTermsInBody(gen, terms.Rhs)
		result = append(result, expr)
	}
	return
}

func connectGeneratedExprs(parent *Expr, children ...*Expr) {
	for _, child := range children {
		child.generatedFrom = parent
		parent.generates = append(parent.generates, child)
	}
}

func expandExprTerm(gen *localVarGenerator, term *Term) (support []*Expr, output *Term) {
	output = term

	switch v := term.Value.(type) {
	case Call:
		for i := 1; i < len(v); i++ {
			var extras []*Expr
			extras, v[i] = expandExprTerm(gen, v[i])
			support = append(support, extras...)
		}
		output = NewTerm(gen.Generate()).SetLocation(term.Location)
		expr := v.MakeExpr(output).SetLocation(term.Location)
		expr.Generated = true
		support = append(support, expr)
	case Ref:
		support = expandExprRef(gen, v)
	case *Array:
		support = expandExprTermArray(gen, v)
	case *object:
		cpy, _ := v.Map(func(k, v *Term) (*Term, *Term, error) {
			extras1, expandedKey := expandExprTerm(gen, k)
			extras2, expandedValue := expandExprTerm(gen, v)
			support = append(support, extras1...)
			support = append(support, extras2...)
			return expandedKey, expandedValue, nil
		})
		output = NewTerm(cpy).SetLocation(term.Location)
	case *set:
		cpy, _ := v.Map(func(x *Term) (*Term, error) {
			extras, expanded := expandExprTerm(gen, x)
			support = append(support, extras...)
			return expanded, nil
		})
		output = NewTerm(cpy).SetLocation(term.Location)
	case *ArrayComprehension:
		support, term := expandExprTerm(gen, v.Term)
		v.Term = term
		v.Body = rewriteExprTermsInBody(gen, appendToBody(v.Body, support...))
	case *SetComprehension:
		support, term := expandExprTerm(gen, v.Term)
		v.Term = term
		v.Body = rewriteExprTermsInBody(gen, appendToBody(v.Body, support...))
	case *ObjectComprehension:
		support, key := expandExprTerm(gen, v.Key)
		v.Body = appendToBody(v.Body, support...)
		v.Key = key
		support, value := expandExprTerm(gen, v.Value)
		v.Value = value
		v.Body = rewriteExprTermsInBody(gen, appendToBody(v.Body, support...))
	case *Not:
		// Note: not strictly needed as long as 'not' can only be a term node, and not a term value
		v.Body = rewriteExprTermsInBody(gen, appendToBody(v.Body, support...))
	}
	return
}

func expandExprRef(gen *localVarGenerator, v []*Term) (support []*Expr) {
	// Start by calling a normal expandExprTerm on all terms.
	for i := range v {
		// A call in a ref, e.g. the opa.runtime() in opa.runtime()[0].foo, is
		// hoisted into a generated local by expandExprTerm below. Record the
		// call that local stands in for, so type errors on this ref render the
		// call rather than the local. The call has to be copied first:
		// expandExprTerm hoists nested calls out of its arguments in place.
		var subject Value
		if call, ok := v[i].Value.(Call); ok {
			subject = call.Copy()
		}

		var extras []*Expr
		extras, v[i] = expandExprTerm(gen, v[i])
		support = append(support, extras...)

		if local, ok := v[i].Value.(Var); ok && subject != nil {
			gen.putSubject(local, subject)
		}
	}

	// Rewrite references in order to support indirect references.  We rewrite
	// e.g.
	//
	//     [1, 2, 3][i]
	//
	// to
	//
	//     __local_var = [1, 2, 3]
	//     __local_var[i]
	//
	// to support these.  This only impacts the reference subject, i.e. the
	// first item in the slice.
	var subject = v[0]
	switch subject.Value.(type) {
	case *Array, Object, Set, *ArrayComprehension, *SetComprehension, *ObjectComprehension, Call:
		f := newEqualityFactory(gen)
		assignToLocal := f.Generate(subject)
		support = append(support, assignToLocal)
		v[0] = assignToLocal.Operand(0)
		gen.recordSubject(v[0].Value.(Var), subject)
	}
	return
}

func expandExprTermArray(gen *localVarGenerator, arr *Array) (support []*Expr) {
	for i := range arr.Len() {
		extras, v := expandExprTerm(gen, arr.Elem(i))
		arr.set(i, v)
		support = append(support, extras...)
	}
	return
}

type localDeclaredVars struct {
	vars []*declaredVarSet

	// rewritten contains a mapping of *all* user-defined variables
	// that have been rewritten whereas vars contains the state
	// from the current query (not any nested queries, and all vars
	// seen).
	rewritten map[Var]Var

	// indicates if an assignment (:= operator) has been seen *ever*
	assignment bool

	// strict-mode diagnostics for assigned and declared vars that are never used,
	// kept apart from the rewrite errors because they're recoverable
	unused Errors
}

type varOccurrence uint8

const (
	newVar varOccurrence = iota
	argVar
	seenVar
	assignedVar
	declaredVar
)

type declaredVarSet struct {
	vs         map[Var]Var
	occurrence map[Var]varOccurrence
	count      map[Var]int
}

func newDeclaredVarSet() *declaredVarSet {
	return &declaredVarSet{
		vs:         map[Var]Var{},
		occurrence: map[Var]varOccurrence{},
		count:      map[Var]int{},
	}
}

func (s *declaredVarSet) clear() *declaredVarSet {
	clear(s.vs)
	clear(s.occurrence)
	clear(s.count)

	return s
}

func newLocalDeclaredVars() *localDeclaredVars {
	return &localDeclaredVars{
		vars:      []*declaredVarSet{newDeclaredVarSet()},
		rewritten: map[Var]Var{},
	}
}

func (s *localDeclaredVars) Clear() {
	var vs *declaredVarSet
	if len(s.vars) > 0 {
		vs = s.vars[0]
	}

	clear(s.vars)
	clear(s.rewritten)

	s.vars = s.vars[:0]
	s.unused = nil

	if vs != nil {
		s.vars = append(s.vars, vs.clear())
	}
	s.vars[0] = util.Or(s.vars[0], newDeclaredVarSet)
	s.assignment = false
}

func (s *localDeclaredVars) Copy() *localDeclaredVars {
	stack := &localDeclaredVars{
		vars: make([]*declaredVarSet, 0, len(s.vars)),
	}

	for i := range s.vars {
		stack.vars = append(stack.vars, newDeclaredVarSet())
		maps.Copy(stack.vars[0].vs, s.vars[i].vs)
		maps.Copy(stack.vars[0].occurrence, s.vars[i].occurrence)
		maps.Copy(stack.vars[0].count, s.vars[i].count)
	}

	stack.rewritten = maps.Clone(s.rewritten)

	return stack
}

func (s *localDeclaredVars) Push() {
	s.vars = append(s.vars, newDeclaredVarSet())
}

func (s *localDeclaredVars) Pop() *declaredVarSet {
	sl := s.vars
	curr := sl[len(sl)-1]
	s.vars = sl[:len(sl)-1]
	return curr
}

func (s localDeclaredVars) Peek() *declaredVarSet {
	return s.vars[len(s.vars)-1]
}

func (s localDeclaredVars) Insert(x, y Var, occurrence varOccurrence) {
	elem := s.vars[len(s.vars)-1]
	elem.vs[x] = y
	elem.occurrence[x] = occurrence
	elem.count[x] = 1

	// If the variable has been rewritten (where x != y, with y being
	// the generated value), store it in the map of rewritten vars.
	// Assume that the generated values are unique for the compilation.
	if x != y {
		s.rewritten[y] = x
	}
}

func (s localDeclaredVars) Declared(x Var) (y Var, ok bool) {
	for _, v := range slices.Backward(s.vars) {
		if y, ok = v.vs[x]; ok {
			return
		}
	}
	return
}

// Occurrence returns a flag that indicates whether x has occurred in the
// current scope.
func (s localDeclaredVars) Occurrence(x Var) varOccurrence {
	return s.vars[len(s.vars)-1].occurrence[x]
}

// GlobalOccurrence returns a flag that indicates whether x has occurred in the
// global scope.
func (s localDeclaredVars) GlobalOccurrence(x Var) (varOccurrence, bool) {
	for _, v := range slices.Backward(s.vars) {
		if occ, ok := v.occurrence[x]; ok {
			return occ, true
		}
	}
	return newVar, false
}

// Seen marks x as seen by incrementing its counter
func (s localDeclaredVars) Seen(x Var) {
	for _, dvs := range slices.Backward(s.vars) {

		if c, ok := dvs.count[x]; ok {
			dvs.count[x] = c + 1
			return
		}
	}

	s.vars[len(s.vars)-1].count[x] = 1
}

// Count returns how many times x has been seen
func (s localDeclaredVars) Count(x Var) int {
	for _, v := range slices.Backward(s.vars) {
		if c, ok := v.count[x]; ok {
			return c
		}
	}

	return 0
}

// rewriteLocalVars rewrites bodies to remove assignment/declaration
// expressions. For example:
//
// a := 1; p[a]
//
// Is rewritten to:
//
// __local0__ = 1; p[__local0__]
//
// During rewriting, assignees are validated to prevent use before declaration.
func rewriteLocalVars(g *localVarGenerator, stack *localDeclaredVars, used VarSet, body Body, strict bool) (Body, map[Var]Var, Errors) {
	var errs Errors
	body, errs = rewriteDeclaredVarsInBody(g, stack, used, body, errs, strict)
	return body, stack.Peek().vs, errs
}

func rewriteDeclaredVarsInBody(g *localVarGenerator, stack *localDeclaredVars, used VarSet, body Body, errs Errors, strict bool) (Body, Errors) {
	var cpy Body

	for i := range body {
		var expr *Expr
		switch {
		case body[i].IsAssignment():
			stack.assignment = true
			expr, errs = rewriteDeclaredAssignment(g, stack, body[i], errs, strict)
		case body[i].IsSome():
			expr, errs = rewriteSomeDeclStatement(g, stack, body[i], errs, strict)
		case body[i].IsEvery():
			expr, errs = rewriteEveryStatement(g, stack, body[i], errs, strict)
		case body[i].IsNot():
			expr, errs = rewriteNotStatement(g, stack, body[i], errs, strict)
		case body[i].IsAnd() || body[i].IsOr():
			expr, errs = rewriteLogicalStatement(g, stack, body[i], errs, strict)
		default:
			expr, errs = rewriteDeclaredVarsInExpr(g, stack, body[i], errs, strict)
		}
		if expr != nil {
			cpy.Append(expr)
		}
	}

	// If the body only contained a var statement it will be empty at this
	// point. Append true to the body to ensure that it's non-empty (zero length
	// bodies are not supported.)
	if len(cpy) == 0 {
		cpy.Append(NewExpr(BooleanTerm(true)))
	}

	checkUnusedAssignedVars(body, stack, used, errs, strict)
	checkUnusedDeclaredVars(body, stack, used, cpy, errs)

	return cpy, errs
}

func checkUnusedAssignedVars(body Body, stack *localDeclaredVars, used VarSet, errs Errors, strict bool) {
	if !strict || len(errs) > 0 || len(stack.unused) > 0 {
		return
	}

	dvs := stack.Peek()

	hasAssignedVars := false
	for _, occ := range dvs.occurrence {
		if occ == assignedVar {
			hasAssignedVars = true
		}
	}
	if !hasAssignedVars {
		return
	}

	var unused VarSet

	for v, occ := range dvs.occurrence {
		// A var that was assigned in this scope must have been seen (used) more than once (the time of assignment) in
		// the same, or nested, scope to be counted as used.
		if !v.IsWildcard() && stack.Count(v) <= 1 && occ == assignedVar && !used.Contains(dvs.vs[v]) {
			if unused == nil {
				unused = NewVarSet()
			}
			unused.Add(dvs.vs[v])
		}
	}

	// rewritten unused
	for v := range used {
		if gv, ok := stack.Declared(v); ok {
			delete(unused, gv)
		}
	}

	if len(unused) == 0 {
		return
	}

	reversed := make(map[Var]Var, len(dvs.vs))
	for k, v := range dvs.vs {
		reversed[v] = k
	}

	for _, gv := range unused.Sorted() {
		found := false
		for i := range body {
			if body[i].Vars(VarVisitorParams{}).Contains(gv) {
				stack.unused = append(stack.unused, NewError(CompileErr, body[i].Loc(), "assigned var %v unused", reversed[gv]))
				found = true
				break
			}
		}
		if !found {
			stack.unused = append(stack.unused, NewError(CompileErr, body[0].Loc(), "assigned var %v unused", reversed[gv]))
		}
	}
}

func checkUnusedDeclaredVars(body Body, stack *localDeclaredVars, used VarSet, cpy Body, errs Errors) {
	// NOTE(tsandall): Do not generate more errors if there are existing
	// declaration errors.
	if len(errs) > 0 || len(stack.unused) > 0 {
		return
	}

	dvs := stack.Peek()

	hasDeclaredVars := false
	for _, occ := range dvs.occurrence {
		if occ == declaredVar {
			hasDeclaredVars = true
		}
	}
	if !hasDeclaredVars {
		return
	}

	declared := NewVarSet()

	for v, occ := range dvs.occurrence {
		if occ == declaredVar {
			declared.Add(dvs.vs[v])
		}
	}

	vis := varVisitorPool.Get().WithParams(VarVisitorParams{SkipWildcardVars: true})
	defer varVisitorPool.Put(vis)

	vis.WalkBody(cpy)
	bodyvars := vis.Vars()

	for v := range used {
		if gv, ok := stack.Declared(v); ok {
			bodyvars.Add(gv)
		} else {
			bodyvars.Add(v)
		}
	}

	dbv := declared.Diff(bodyvars)
	if dbv.DiffCount(used) == 0 {
		return
	}

	reversed := make(map[Var]Var, len(dvs.vs))
	for k, v := range dvs.vs {
		reversed[v] = k
	}

	var varsDeclaredInExpr VarSet

	for _, gv := range dbv.Diff(used).Sorted() {
		rv := reversed[gv]
		if !rv.IsGenerated() {
			// Scan through body exprs, looking for a match between the
			// bad var's original name, and each expr's declared vars.
			foundUnusedVarByName := false
			if varsDeclaredInExpr == nil {
				varsDeclaredInExpr = NewVarSet()
			}

			for i := range body {
				clear(varsDeclaredInExpr)
				varsDeclaredInExpr = declaredVars(body[i], varsDeclaredInExpr)
				if varsDeclaredInExpr.Contains(rv) {
					// TODO(philipc): Clean up the offset logic here when the parser
					// reports more accurate locations.
					stack.unused = append(stack.unused, NewError(CompileErr, body[i].Loc(), "declared var %v unused", rv))
					foundUnusedVarByName = true
					break
				}
			}
			// Default error location returned.
			if !foundUnusedVarByName {
				stack.unused = append(stack.unused, NewError(CompileErr, body[0].Loc(), "declared var %v unused", rv))
			}
		}
	}
}

func rewriteEveryStatement(g *localVarGenerator, stack *localDeclaredVars, e *Expr, errs Errors, strict bool) (*Expr, Errors) {
	every := e.Terms.(*Every)

	errs = rewriteDeclaredVarsInTermRecursive(g, stack, every.Domain, errs, strict)

	stack.Push()
	defer stack.Pop()

	// if the key exists, rewrite
	if every.Key != nil {
		if v := every.Key.Value.(Var); !v.IsWildcard() {
			gv, err := rewriteDeclaredVar(g, stack, v, declaredVar)
			if err != nil {
				return nil, append(errs, newErrorString(CompileErr, every.Loc(), err.Error()))
			}
			every.Key.Value = gv
		}
	} else { // if the key doesn't exist, add dummy local
		every.Key = NewTerm(g.Generate())
	}

	// value is always present
	if v := every.Value.Value.(Var); !v.IsWildcard() {
		gv, err := rewriteDeclaredVar(g, stack, v, declaredVar)
		if err != nil {
			return nil, append(errs, newErrorString(CompileErr, every.Loc(), err.Error()))
		}
		every.Value.Value = gv
	}

	used := NewVarSet()
	every.Body, errs = rewriteDeclaredVarsInBody(g, stack, used, every.Body, errs, strict)

	return rewriteDeclaredVarsInExpr(g, stack, e, errs, strict)
}

func rewriteSomeDeclStatement(g *localVarGenerator, stack *localDeclaredVars, e *Expr, errs Errors, strict bool) (*Expr, Errors) {
	decl := e.Terms.(*SomeDecl)

	for i := range decl.Symbols {
		switch v := decl.Symbols[i].Value.(type) {
		case Var:
			if _, err := rewriteDeclaredVar(g, stack, v, declaredVar); err != nil {
				return nil, append(errs, newErrorString(CompileErr, decl.Loc(), err.Error()))
			}
		case Call:
			var key, val, container *Term
			switch len(v) {
			case 4: // member3
				key = v[1]
				val = v[2]
				container = v[3]
			case 3: // member
				key = NewTerm(g.Generate())
				val = v[1]
				container = v[2]
			}

			// Vars bound by this `some .. in` must not also appear in the domain.
			boundVis := varVisitorPool.Get().WithParams(VarVisitorParams{
				SkipRefHead:      true,
				SkipObjectKeys:   true,
				SkipClosures:     true,
				SkipWildcardVars: true,
			})
			if key != nil {
				boundVis.walkTerm(key)
			}
			if val != nil {
				boundVis.walkTerm(val)
			}
			bound := boundVis.Vars().Copy()
			domainVis := varVisitorPool.Get().WithParams(VarVisitorParams{SkipClosures: true, SkipWildcardVars: true})
			domainVis.Walk(container)
			nerrs := len(errs)
			for _, v0 := range bound.Intersect(domainVis.Vars()).Sorted() {
				errs = append(errs, NewError(CompileErr, decl.Loc(), "var %v assigned before", v0))
			}
			varVisitorPool.Put(boundVis, domainVis)
			if len(errs) > nerrs {
				return nil, errs
			}

			// We don't need this anymore, so we can reuse the term
			eqVarTerm := decl.Symbols[i]
			eqVarTerm.Value = Interned.Refs.Equality[0].Value

			switch c := container.Value.(type) {
			case Ref:
				e.Terms = []*Term{RefTerm(eqVarTerm), val, RefTerm(append(c, key)...)}
			default:
				e.Terms = []*Term{RefTerm(eqVarTerm), val, RefTerm(container, key)}
			}

			output := bound // can be reused as it gets cleared directly in outputVarsForExprEq

			for _, v0 := range outputVarsForExprEq(e, container.Vars(), output).Sorted() {
				if _, err := rewriteDeclaredVar(g, stack, v0, declaredVar); err != nil {
					return nil, append(errs, newErrorString(CompileErr, decl.Loc(), err.Error()))
				}
			}
			return rewriteDeclaredVarsInExpr(g, stack, e, errs, strict)
		}
	}
	return nil, errs
}

func rewriteNotStatement(g *localVarGenerator, stack *localDeclaredVars, e *Expr, errs Errors, strict bool) (*Expr, Errors) {
	if not := e.Terms.(*Not); !not.ExplicitBody {
		// Only explicit not bodies are allowed to declare vars.
		numErrsBefore := len(errs)
		errs = rewriteDeclaredVarsInImplicitBody(g, stack, not.Body, errAssignInNegated, errs, strict)
		if len(errs) > numErrsBefore {
			return e, errs
		}
		return rewriteDeclaredVarsInExpr(g, stack, e, errs, strict)
	}

	not := e.Terms.(*Not)

	stack.Push()
	defer stack.Pop()

	used := NewVarSet()
	not.Body, errs = rewriteDeclaredVarsInBody(g, stack, used, not.Body, errs, strict)

	return rewriteDeclaredVarsInExpr(g, stack, e, errs, strict)
}

func rewriteLogicalStatement(g *localVarGenerator, stack *localDeclaredVars, e *Expr, errs Errors, strict bool) (*Expr, Errors) {
	numErrsBefore := len(errs)

	switch t := e.Terms.(type) {
	case *LogicalAnd:
		t.Lhs, errs = rewriteLogicalOperand(g, stack, t.Lhs, t.ExplicitLhs, errAssignInAndOperand, errs, strict)
		t.Rhs, errs = rewriteLogicalOperand(g, stack, t.Rhs, t.ExplicitRhs, errAssignInAndOperand, errs, strict)
	case *LogicalOr:
		t.Lhs, errs = rewriteLogicalOperand(g, stack, t.Lhs, t.ExplicitLhs, errAssignInOrOperand, errs, strict)
		t.Rhs, errs = rewriteLogicalOperand(g, stack, t.Rhs, t.ExplicitRhs, errAssignInOrOperand, errs, strict)
	}

	if len(errs) > numErrsBefore {
		return e, errs
	}

	return rewriteDeclaredVarsInExpr(g, stack, e, errs, strict)
}

func rewriteLogicalOperand(g *localVarGenerator, stack *localDeclaredVars, body Body, explicit bool, errMsg string, errs Errors, strict bool) (Body, Errors) {
	if explicit {
		return rewriteLogicalOperandBody(g, stack, body, errs, strict)
	}

	// Only explicit operand bodies are allowed to declare vars.
	return body, rewriteDeclaredVarsInImplicitBody(g, stack, body, errMsg, errs, strict)
}

func rewriteLogicalOperandBody(g *localVarGenerator, stack *localDeclaredVars, body Body, errs Errors, strict bool) (Body, Errors) {
	stack.Push()
	defer stack.Pop()

	used := NewVarSet()
	return rewriteDeclaredVarsInBody(g, stack, used, body, errs, strict)
}

// rewriteDeclaredVarsInImplicitBody rejects assignments made directly in an implicit
// and/or operand or not body. These contribute no bindings to the enclosing body,
// so the assignment is dead code. Only assignments need rejecting, as the parser
// doesn't allow some/every in an implicit body.
func rewriteDeclaredVarsInImplicitBody(g *localVarGenerator, stack *localDeclaredVars, body Body, errMsg string, errs Errors, strict bool) Errors {
	for i := range body {
		switch {
		case body[i].IsAssignment():
			errs = append(errs, newErrorString(CompileErr, body[i].Loc(), errMsg))
		case body[i].IsNot():
			body[i], errs = rewriteNotStatement(g, stack, body[i], errs, strict)
		case body[i].IsAnd(), body[i].IsOr():
			body[i], errs = rewriteLogicalStatement(g, stack, body[i], errs, strict)
		}
	}
	return errs
}

func rewriteDeclaredVarsInExpr(g *localVarGenerator, stack *localDeclaredVars, expr *Expr, errs Errors, strict bool) (*Expr, Errors) {
	vis := NewGenericVisitor(func(x any) (stop bool) {
		// Note: we don't include *Not nodes here, as such bodies are
		// allowed to contain assignments; e.g. 'not {x := input.x; f(x)}'
		switch x := x.(type) {
		case *Term:
			stop, errs = rewriteDeclaredVarsInTerm(g, stack, x, errs, strict)
		case *With:
			stop, errs = true, rewriteDeclaredVarsInWithRecursive(g, stack, x, errs, strict)
		}
		return stop
	})
	vis.Walk(expr)
	return expr, errs
}

func rewriteDeclaredAssignment(g *localVarGenerator, stack *localDeclaredVars, expr *Expr, errs Errors, strict bool) (*Expr, Errors) {
	if expr.Negated {
		return expr, append(errs, newErrorString(CompileErr, expr.Location, errAssignInNegated))
	}

	if !validEqAssignArgCount(expr) {
		return expr, errs
	}

	numErrsBefore := len(errs)

	// Rewrite terms on right hand side capture seen vars and recursively
	// process comprehensions before left hand side is processed. Also
	// rewrite with modifier.
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, expr.Operand(1), errs, strict)

	for _, w := range expr.With {
		errs = rewriteDeclaredVarsInTermRecursive(g, stack, w.Value, errs, strict)
	}

	// Rewrite vars on left hand side with unique names. Catch redeclaration
	// and invalid term types here.
	var vis func(t *Term) bool

	vis = func(t *Term) bool {
		switch v := t.Value.(type) {
		case Var:
			if gv, err := rewriteDeclaredVar(g, stack, v, assignedVar); err != nil {
				errs = append(errs, newErrorString(CompileErr, t.Location, err.Error()))
			} else {
				t.Value = gv
			}
			return true
		case *Array:
			return false
		case *object:
			v.Foreach(func(_, v *Term) {
				WalkTerms(v, vis)
			})
			return true
		case Ref:
			if RootDocumentRefs.Contains(t) {
				if gv, err := rewriteDeclaredVar(g, stack, v[0].Value.(Var), assignedVar); err != nil {
					errs = append(errs, newErrorString(CompileErr, t.Location, err.Error()))
				} else {
					t.Value = gv
				}
				return true
			}
		}
		errs = append(errs, NewError(CompileErr, t.Location, "cannot assign to %v", ValueName(t.Value)))
		return true
	}

	WalkTerms(expr.Operand(0), vis)

	if len(errs) == numErrsBefore {
		loc := expr.Operator()[0].Location
		expr.SetOperator(RefTerm(VarTerm(Equality.Name).SetLocation(loc)).SetLocation(loc))
		expr.fromAssignment = true
	}

	return expr, errs
}

func rewriteDeclaredVarsInTerm(g *localVarGenerator, stack *localDeclaredVars, term *Term, errs Errors, strict bool) (bool, Errors) {
	switch v := term.Value.(type) {
	case Var:
		if gv, ok := stack.Declared(v); ok {
			// don't allocate for boxing Var -> Value unless it changed
			if gv != v {
				term.Value = gv
			}
			stack.Seen(v)
		} else if stack.Occurrence(v) == newVar {
			stack.Insert(v, v, seenVar)
		}
	case Ref:
		if RootDocumentRefs.Contains(term) {
			x := v[0].Value.(Var)
			if occ, ok := stack.GlobalOccurrence(x); ok && occ != seenVar {
				// don't allocate for boxing Var -> Value unless it changed
				if gv, _ := stack.Declared(x); gv != x {
					term.Value = gv
				}
			}

			return true, errs
		}
		return false, errs
	case Call:
		ref := v[0]
		WalkVars(ref, func(v Var) bool {
			if gv, ok := stack.Declared(v); ok && gv != v {
				// We will rewrite the ref of a function call, which is never ok since we don't have first-class functions.
				errs = append(errs, NewError(CompileErr, term.Location, "called function %s shadowed", ref))
				return true
			}
			return false
		})
		return false, errs
	case *object:
		term.Value, _ = v.Map(func(k, v *Term) (*Term, *Term, error) {
			kcpy := k
			if !IsScalar(k.Value) {
				kcpy = k.Copy()
				errs = rewriteDeclaredVarsInTermRecursive(g, stack, kcpy, errs, strict)
			}
			if !IsScalar(v.Value) {
				errs = rewriteDeclaredVarsInTermRecursive(g, stack, v, errs, strict)
			}
			return kcpy, v, nil
		})
	case *set:
		term.Value, _ = v.Map(func(elem *Term) (*Term, error) {
			if IsScalar(elem.Value) {
				return elem, nil
			}
			elemcpy := elem.Copy()
			errs = rewriteDeclaredVarsInTermRecursive(g, stack, elemcpy, errs, strict)
			return elemcpy, nil
		})
	case *ArrayComprehension:
		errs = rewriteDeclaredVarsInArrayComprehension(g, stack, v, errs, strict)
	case *SetComprehension:
		errs = rewriteDeclaredVarsInSetComprehension(g, stack, v, errs, strict)
	case *ObjectComprehension:
		errs = rewriteDeclaredVarsInObjectComprehension(g, stack, v, errs, strict)
	default:
		return false, errs
	}
	return true, errs
}

func rewriteDeclaredVarsInTermRecursive(g *localVarGenerator, stack *localDeclaredVars, term *Term, errs Errors, strict bool) Errors {
	WalkTerms(term, func(t *Term) (stop bool) {
		stop, errs = rewriteDeclaredVarsInTerm(g, stack, t, errs, strict)
		return stop
	})
	return errs
}

func rewriteDeclaredVarsInWithRecursive(g *localVarGenerator, stack *localDeclaredVars, w *With, errs Errors, strict bool) Errors {
	// NOTE(sr): `with input as` and `with input.a.b.c as` are deliberately skipped here: `input` could
	// have been shadowed by a local variable/argument but should NOT be replaced in the `with` target.
	//
	// We cannot drop `input` from the stack since it's conceivable to do `with input[input] as` where
	// the second input is meant to be the local var. It's a terrible idea, but when you're shadowing
	// `input` those might be your thing.
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, w.Target, errs, strict)
	if sdwInput, ok := stack.Declared(InputRootDocument.Value.(Var)); ok { // Was "input" shadowed...
		switch value := w.Target.Value.(type) {
		case Var:
			if sdwInput == value { // ...and replaced? If so, fix it
				w.Target.Value = InputRootRef
			}
		case Ref:
			if sdwInput.Equal(value[0].Value) {
				w.Target.Value.(Ref)[0].Value = InputRootDocument.Value
			}
		}
	}
	// No special handling of the `with` value
	return rewriteDeclaredVarsInTermRecursive(g, stack, w.Value, errs, strict)
}

func rewriteDeclaredVarsInTemplateString(g *localVarGenerator, stack *localDeclaredVars, ts *TemplateString, errs Errors, strict bool) Errors {
	for i, p := range ts.Parts {
		if expr, ok := p.(*Expr); ok {
			stack.Push()
			ts.Parts[i], errs = rewriteDeclaredVarsInExpr(g, stack, expr, errs, strict)
			stack.Pop()
		}
	}

	return errs
}

func rewriteDeclaredVarsInArrayComprehension(g *localVarGenerator, stack *localDeclaredVars, v *ArrayComprehension, errs Errors, strict bool) Errors {
	used := v.Term.Vars()

	stack.Push()
	v.Body, errs = rewriteDeclaredVarsInBody(g, stack, used, v.Body, errs, strict)
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, v.Term, errs, strict)
	stack.Pop()
	return errs
}

func rewriteDeclaredVarsInSetComprehension(g *localVarGenerator, stack *localDeclaredVars, v *SetComprehension, errs Errors, strict bool) Errors {
	used := v.Term.Vars()

	stack.Push()
	v.Body, errs = rewriteDeclaredVarsInBody(g, stack, used, v.Body, errs, strict)
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, v.Term, errs, strict)
	stack.Pop()
	return errs
}

func rewriteDeclaredVarsInObjectComprehension(g *localVarGenerator, stack *localDeclaredVars, v *ObjectComprehension, errs Errors, strict bool) Errors {
	used := NewVarSet()
	used.Update(v.Key.Vars())
	used.Update(v.Value.Vars())

	stack.Push()
	v.Body, errs = rewriteDeclaredVarsInBody(g, stack, used, v.Body, errs, strict)
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, v.Key, errs, strict)
	errs = rewriteDeclaredVarsInTermRecursive(g, stack, v.Value, errs, strict)
	stack.Pop()
	return errs
}

func rewriteDeclaredVar(g *localVarGenerator, stack *localDeclaredVars, v Var, occ varOccurrence) (gv Var, err error) {
	switch stack.Occurrence(v) {
	case seenVar:
		return gv, fmt.Errorf("var %v referenced above", v)
	case assignedVar:
		return gv, fmt.Errorf("var %v assigned above", v)
	case declaredVar:
		return gv, fmt.Errorf("var %v declared above", v)
	case argVar:
		return gv, fmt.Errorf("arg %v redeclared", v)
	}
	gv = g.Generate()
	stack.Insert(v, gv, occ)
	return
}

// rewriteWithModifiersInBody will rewrite the body so that with modifiers do
// not contain terms that require evaluation as values. If this function
// encounters an invalid with modifier target then it will raise an error.
func rewriteWithModifiersInBody(c *Compiler, unsafeBuiltinsMap map[string]struct{}, f *equalityFactory, body Body) (Body, *Error) {
	var result Body
	for i := range body {
		exprs, err := rewriteWithModifier(c, unsafeBuiltinsMap, f, body[i])
		if err != nil {
			return nil, err
		}
		if len(exprs) > 0 {
			for _, expr := range exprs {
				result.Append(expr)
			}
		} else {
			result.Append(body[i])
		}
	}
	return result, nil
}

func rewriteWithModifier(c *Compiler, unsafeBuiltinsMap map[string]struct{}, f *equalityFactory, expr *Expr) ([]*Expr, *Error) {

	var result []*Expr
	for i := range expr.With {
		eval, err := validateWith(c, unsafeBuiltinsMap, expr, i)
		if err != nil {
			return nil, err
		}

		if eval {
			eq := f.Generate(expr.With[i].Value)
			result = append(result, eq)
			expr.With[i].Value = eq.Operand(0)
		}
	}

	return append(result, expr), nil
}

func validateWith(c *Compiler, unsafeBuiltinsMap map[string]struct{}, expr *Expr, i int) (bool, *Error) {
	target, value := expr.With[i].Target, expr.With[i].Value

	// Ensure that values that are built-ins are rewritten to Ref (not Var)
	if v, ok := value.Value.(Var); ok {
		if _, ok := c.builtins[v.String()]; ok {
			value.Value = Ref([]*Term{NewTerm(v)})
		}
	}
	isBuiltinRefOrVar, err := isBuiltinRefOrVar(c.builtins, unsafeBuiltinsMap, target)
	if err != nil {
		return false, err
	}

	isAllowedUnknownFuncCall := false
	if c.allowUndefinedFuncCalls {
		switch target.Value.(type) {
		case Ref, Var:
			isAllowedUnknownFuncCall = true
		}
	}

	switch {
	case isDataRef(target):
		ref := target.Value.(Ref)
		targetNode := c.RuleTree
		for i := range len(ref) - 1 {
			child := targetNode.Child(ref[i].Value)
			if child == nil {
				break
			} else if len(child.Values) > 0 {
				return false, NewError(CompileErr, target.Loc(), "with keyword cannot partially replace virtual document(s)")
			}
			targetNode = child
		}

		if targetNode != nil {
			// NOTE(sr): at this point in the compiler stages, we don't have a fully-populated
			// TypeEnv yet -- so we have to make do with this check to see if the replacement
			// target is a function. It's probably wrong for arity-0 functions, but those are
			// and edge case anyways.
			if child := targetNode.Child(ref[len(ref)-1].Value); child != nil {
				for _, r := range child.Values {
					if len(r.Head.Args) > 0 {
						if ok, err := validateWithFunctionValue(c.builtins, unsafeBuiltinsMap, c.RuleTree, value); err != nil || ok {
							return false, err // err may be nil
						}
					}
				}
			}
		}

		// If the with-value is a ref to a function, but not a call, we can't rewrite it
		if r, ok := value.Value.(Ref); ok {
			// TODO: check that target ref doesn't exist?
			if valueNode := c.RuleTree.Find(r); valueNode != nil {
				for _, r := range valueNode.Values {
					if len(r.Head.Args) > 0 {
						return false, nil
					}
				}
			}
		}
	case isInputRef(target): // ok, valid
	case isBuiltinRefOrVar:
		// NOTE(sr): first we ensure that parsed Var builtins (`count`, `concat`, etc)
		// are rewritten to their proper Ref convention
		if v, ok := target.Value.(Var); ok {
			target.Value = Ref([]*Term{NewTerm(v)})
		}

		targetRef := target.Value.(Ref)
		bi := c.builtins[targetRef.String()] // safe because isBuiltinRefOrVar checked this
		if err := validateWithBuiltinTarget(bi, targetRef, target.Loc()); err != nil {
			return false, err
		}

		if ok, err := validateWithFunctionValue(c.builtins, unsafeBuiltinsMap, c.RuleTree, value); err != nil || ok {
			return false, err // err may be nil
		}
	case isAllowedUnknownFuncCall:
		// The target isn't a ref to the input doc, data doc, or a known built-in, but it might be a ref to an unknown built-in.
		return false, nil
	default:
		return false, NewError(TypeErr, target.Location, "with keyword target must reference existing %v, %v, or a function", InputRootDocument, DefaultRootDocument)
	}
	return requiresEval(value), nil
}

func validateWithBuiltinTarget(bi *Builtin, target Ref, loc *location.Location) *Error {
	switch bi.Name {
	case Equality.Name,
		RegoMetadataChain.Name,
		RegoMetadataRule.Name:
		return NewError(CompileErr, loc, "with keyword replacing built-in function: replacement of %q invalid", bi.Name)
	}

	switch {
	case len(target) > 0 && Var("internal").Equal(target[0].Value):
		return NewError(CompileErr, loc, "with keyword replacing built-in function: replacement of internal function %q invalid", target)

	case bi.Relation:
		return NewError(CompileErr, loc, "with keyword replacing built-in function: target must not be a relation")

	case bi.Decl.Result() == nil:
		return NewError(CompileErr, loc, "with keyword replacing built-in function: target must not be a void function")
	}
	return nil
}

func validateWithFunctionValue(bs map[string]*Builtin, unsafeMap map[string]struct{}, ruleTree *TreeNode, value *Term) (bool, *Error) {
	if v, ok := value.Value.(Ref); ok {
		if ruleTree.Find(v) != nil { // ref exists in rule tree
			return true, nil
		}
	}
	return isBuiltinRefOrVar(bs, unsafeMap, value)
}

func isInputRef(term *Term) bool {
	ref, ok := term.Value.(Ref)
	return ok && ref.HasPrefix(InputRootRef)
}

func isDataRef(term *Term) bool {
	ref, ok := term.Value.(Ref)
	return ok && ref.HasPrefix(DefaultRootRef)
}

func isBuiltinRefOrVar(bs map[string]*Builtin, unsafeBuiltinsMap map[string]struct{}, term *Term) (bool, *Error) {
	switch v := term.Value.(type) {
	case Ref, Var:
		vs := v.String()
		if _, ok := unsafeBuiltinsMap[vs]; ok {
			return false, NewError(CompileErr, term.Location, "with keyword replacing built-in function: target must not be unsafe: %q", v)
		}
		_, ok := bs[vs]
		return ok, nil
	}
	return false, nil
}

func safetyErrorSlice(unsafe unsafeVars, rewritten map[Var]Var, scope string) (result Errors) {
	if len(unsafe) == 0 {
		return
	}

	assignmentLHS := assignmentLHSVars(unsafe, rewritten)

	pairs := unsafe.Vars()
	hasNonAssignmentLHS := false
	for _, pair := range pairs {
		v := pair.Var
		if w, ok := rewritten[v]; ok {
			v = w
		}
		if !v.IsGenerated() && !assignmentLHS.Contains(v) && !assignmentLHS.Contains(pair.Var) {
			hasNonAssignmentLHS = true
			break
		}
	}

	for _, pair := range pairs {
		v := pair.Var
		if w, ok := rewritten[v]; ok {
			v = w
		}
		if !v.IsGenerated() {
			if hasNonAssignmentLHS && (assignmentLHS.Contains(v) || assignmentLHS.Contains(pair.Var)) {
				continue
			}
			if keyword.FutureBits.Has(keyword.Named(v)) {
				result = append(result, NewError(UnsafeVarErr, pair.Loc,
					"var %[1]v is unsafe%[2]v (hint: `import future.keywords.%[1]v` to import a future keyword)", v, scope))
				continue
			}
			result = append(result, NewError(UnsafeVarErr, pair.Loc, "var %v is unsafe%v", v, scope))
		}
	}

	if len(result) > 0 {
		return
	}

	// If the expression contains unsafe generated variables, report which
	// expressions are unsafe instead of the variables that are unsafe (since
	// the latter are not meaningful to the user.)
	exprPairs := util.SortedFunc(unsafe.Slice(), func(a, b unsafePair) int {
		return a.Expr.Location.Compare(b.Expr.Location)
	})

	// Report at most one error per generated variable.
	seen := NewVarSet()

	for _, expr := range exprPairs {
		before := len(seen)
		for v := range expr.Vars {
			if v.IsGenerated() {
				seen.Add(v)
			}
		}
		if len(seen) > before {
			result = append(result, NewError(UnsafeVarErr, expr.Expr.Location, "expression is unsafe%v", scope))
		}
	}

	return
}

func assignmentLHSVars(unsafe unsafeVars, rewritten map[Var]Var) VarSet {
	lhs := NewVarSet()
	for expr := range unsafe {
		if !expr.fromAssignment || !validEqAssignArgCount(expr) {
			continue
		}
		WalkVars(expr.Operand(0), func(v Var) bool {
			lhs.Add(v)
			if w, ok := rewritten[v]; ok {
				lhs.Add(w)
			}
			return false
		})
	}
	return lhs
}

// ruleScopes resolves the "in rule ..." label appended to safety errors for the
// rules of one module, which is only added where a line holds rules of more than
// one name and the location alone is ambiguous. Its index of those lines is built
// on first use, once per module rather than once per error, as the safety stages
// keep reporting errors after the error limit is reached.
type ruleScopes struct {
	module *Module
	rows   map[int]struct{}
	built  bool
}

func (s *ruleScopes) scope(rule *Rule) string {
	if s == nil || s.module == nil || rule.Location == nil {
		return ""
	}

	if !s.built {
		s.rows = sharedRuleRows(s.module)
		s.built = true
	}

	if _, ok := s.rows[rule.Location.Row]; !ok {
		return ""
	}

	// The ground prefix of the head ref is the rule's name: any dynamic part
	// (e.g. the key in p[k]) may have been rewritten to a generated local by an
	// earlier compiler stage, and isn't needed to identify the rule.
	return " in rule " + rule.Head.Ref().GroundPrefix().String()
}

// sharedRuleRows returns the source rows of module that hold rules of more than
// one name.
func sharedRuleRows(module *Module) map[int]struct{} {
	var shared map[int]struct{}
	first := map[int]Ref{}

	WalkRules(module, func(rule *Rule) bool {
		if rule.Location == nil {
			return false
		}

		row := rule.Location.Row
		name := rule.Head.Ref().GroundPrefix()

		if prev, ok := first[row]; !ok {
			first[row] = name
		} else if !prev.Equal(name) {
			if shared == nil {
				shared = map[int]struct{}{}
			}
			shared[row] = struct{}{}
		}

		return false
	})

	return shared
}

func checkUnsafeBuiltins(unsafeBuiltinsMap map[string]struct{}, node any) Errors {
	var errs Errors
	WalkExprs(node, func(x *Expr) bool {
		if x.IsCall() {
			operator := x.Operator().String()
			if _, ok := unsafeBuiltinsMap[operator]; ok {
				errs = append(errs, NewError(TypeErr, x.Loc(), "unsafe built-in function calls in expression: %v", operator))
			}
		}
		return false
	})
	return errs
}

func rewriteVarsInRef(vars ...map[Var]Var) varRewriter {
	return func(node Ref) Ref {
		i, _ := TransformVars(node, func(v Var) (Value, error) {
			for _, m := range vars {
				if u, ok := m[v]; ok {
					return u, nil
				}
			}
			return v, nil
		})
		return i.(Ref)
	}
}

// mergeRefSubjects merges src into dst, allocating dst if needed.
func mergeRefSubjects(dst, src map[Var]Value) map[Var]Value {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[Var]Value, len(src))
	}
	maps.Copy(dst, src)
	return dst
}

// rewriteRefErrVars returns a varRewriter for rendering refs in errors.
// Beyond the var-to-var mappings of rewriteVarsInRef, it substitutes generated
// locals recorded in localVarGenerator.subjects with the original term (so
// errors show [1, 2][i] rather than __local0__[i]). It operates on a copy.
func rewriteRefErrVars(subjects map[Var]Value, vars ...map[Var]Var) varRewriter {
	return func(node Ref) Ref {
		i, _ := TransformVars(node.Copy(), func(v Var) (Value, error) {
			if val, ok := subjects[v]; ok {
				return CopyValue(val), nil
			}
			for _, m := range vars {
				if u, ok := m[v]; ok {
					return u, nil
				}
			}
			return v, nil
		})
		return i.(Ref)
	}
}

type ruleRefSet struct {
	s []ruleRef
}

// AddPrefix inserts r into the set if r is not prefixed by any existing
// refs in the set. If any existing refs are prefixed by r, those existing
// refs are removed.
func (rs *ruleRefSet) AddPrefix(r ruleRef) {
	for i := range rs.s {
		if r.ref.HasPrefix(rs.s[i].ref) {
			return
		}
	}
	cpy := []ruleRef{r}
	for i := range rs.s {
		if !rs.s[i].ref.HasPrefix(r.ref) {
			cpy = append(cpy, rs.s[i])
		}
	}
	rs.s = cpy
}
